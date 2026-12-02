package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
	"harbor/internal/database"
)

// ResettableCollections hold a business's operational records. A platform
// reset deletes every document in them for that account. Users are handled
// separately so the owner admin survives. The account, its subscription
// (bills, payments, events) and ID counters are kept: counters keep running so
// a new record never reuses an ID or invoice number already given out.
var ResettableCollections = []string{
	"stockMovements", "stocks", "paymentAllocations", "payments", "invoices",
	"settlements", "partnerCashEntries", "trips", "orders", "purchaseOrders",
	"suppliers", "coupons", "customers", "vehicles", "locations", "warehouses",
	"variants", "products", "priceLists", "supplierPayments", "supplierReturns",
	"customerReturns", "expenses", "recipes", "productionRuns", "batches",
}

type BusinessResetInput struct {
	// ConfirmBusinessName must equal the business name (case-insensitive).
	ConfirmBusinessName string `json:"confirmBusinessName"`
	Reason              string `json:"reason"`
}
type BusinessResetResult struct {
	AccountID      string           `json:"accountId"`
	BusinessName   string           `json:"businessName"`
	OwnerUserID    string           `json:"ownerUserId"`
	Deleted        map[string]int64 `json:"deleted"`
	UsersDeleted   int64            `json:"usersDeleted"`
	TotalDeleted   int64            `json:"totalDeleted"`
	ResetAt        time.Time        `json:"resetAt"`
	ResumedPartial bool             `json:"resumedPartial"`
}

var errBusinessResetting = apperr.New(423, "BUSINESS_RESETTING", "This business's data is being reset. Try again in a few minutes")

func validateBusinessReset(account BusinessAccount, in BusinessResetInput) error {
	if strings.TrimSpace(in.Reason) == "" {
		return apperr.Validation("A reason is required to reset business data")
	}
	if err := validText(in.Reason); err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(in.ConfirmBusinessName), strings.TrimSpace(account.BusinessName)) {
		return apperr.Validation("Type the business name exactly to confirm the reset")
	}
	return nil
}

// ResetBusinessData permanently deletes a tenant's operational data and every
// user except the owner admin. Platform owner only. It runs in three steps so
// a very large business never needs one huge transaction:
//  1. lock: flag the account resetInProgress (tenant logins and transactions
//     are refused from this point; in-flight tenant transactions conflict on
//     the account document and retry into the refusal),
//  2. delete each collection for the account,
//  3. finish: clear the flag, tidy the owner login and record a platform event.
//
// If step 2 is interrupted the flag stays set; calling reset again resumes.
func (s *Store) ResetBusinessData(ctx context.Context, a Actor, id string, in BusinessResetInput) (BusinessResetResult, error) {
	out := BusinessResetResult{AccountID: id, Deleted: map[string]int64{}}
	if !database.ValidAccountID(id) {
		return out, apperr.Validation("A valid business is required")
	}
	in.Reason = strings.TrimSpace(in.Reason)
	var account BusinessAccount
	err := s.platformTx(ctx, a, func(sc mongo.SessionContext) error {
		err := s.rawIdentity("accounts").FindOne(sc, bson.M{"accountId": id}).Decode(&account)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return apperr.NotFound()
		}
		if err != nil {
			return err
		}
		if err := validateBusinessReset(account, in); err != nil {
			return err
		}
		out.ResumedPartial = account.ResetInProgress
		if account.OwnerUserID == "" {
			return apperr.Conflict("OWNER_MISSING", "This business has no owner login to keep")
		}
		var owner User
		err = s.rawIdentity("users").FindOne(sc, bson.M{"accountId": id, "userId": account.OwnerUserID}).Decode(&owner)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return apperr.Conflict("OWNER_MISSING", "This business has no owner login to keep")
		}
		if err != nil {
			return err
		}
		_, err = s.rawIdentity("accounts").UpdateOne(sc, bson.M{"accountId": id}, bson.M{"$set": bson.M{"resetInProgress": true, "updatedAt": s.now().UTC()}, "$inc": bson.M{"revision": 1}})
		if err != nil {
			return err
		}
		return s.platformEvent(sc, a, "businessDataResetStarted", id, in.Reason)
	})
	if err != nil {
		return out, err
	}
	out.BusinessName, out.OwnerUserID = account.BusinessName, account.OwnerUserID

	for _, name := range ResettableCollections {
		res, err := s.rawIdentity(name).DeleteMany(ctx, bson.M{"accountId": id})
		if err != nil {
			return out, err
		}
		out.Deleted[name] = res.DeletedCount
		out.TotalDeleted += res.DeletedCount
	}
	res, err := s.rawIdentity("users").DeleteMany(ctx, bson.M{"accountId": id, "userId": bson.M{"$ne": account.OwnerUserID}})
	if err != nil {
		return out, err
	}
	out.UsersDeleted = res.DeletedCount
	out.TotalDeleted += res.DeletedCount

	err = s.platformTx(ctx, a, func(sc mongo.SessionContext) error {
		now := s.now().UTC()
		// Locations and vans no longer exist; the owner keeps an admin login.
		if _, err := s.rawIdentity("users").UpdateOne(sc, bson.M{"accountId": id, "userId": account.OwnerUserID}, bson.M{"$set": bson.M{"role": Admin, "isActive": true, "locationIds": []string{}, "updatedAt": now}, "$unset": bson.M{"assignedVehicleId": ""}, "$inc": bson.M{"revision": 1}}); err != nil {
			return err
		}
		if _, err := s.rawIdentity("accounts").UpdateOne(sc, bson.M{"accountId": id}, bson.M{"$set": bson.M{"resetInProgress": false, "dataResetAt": now, "updatedAt": now}, "$inc": bson.M{"revision": 1}}); err != nil {
			return err
		}
		out.ResetAt = now
		return s.platformEvent(sc, a, "businessDataReset", id, in.Reason)
	})
	return out, err
}
