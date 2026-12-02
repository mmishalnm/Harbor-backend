package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readconcern"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"
	"harbor/internal/config"
)

type DB struct {
	Client *mongo.Client
	Mongo  *mongo.Database
}

func Open(ctx context.Context, c config.Config) (*DB, error) {
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(c.MongoURI).SetServerSelectionTimeout(8*time.Second))
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*DB, error) { _ = client.Disconnect(context.Background()); return nil, err }
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		return fail(err)
	}
	var hello struct {
		SetName string `bson:"setName"`
		Msg     string `bson:"msg"`
	}
	if err := client.Database("admin").RunCommand(ctx, bson.M{"hello": 1}).Decode(&hello); err != nil {
		return fail(err)
	}
	if hello.SetName == "" && hello.Msg != "isdbgrid" {
		return fail(fmt.Errorf("MongoDB must be a replica set or sharded cluster: transactions are required"))
	}
	return &DB{client, client.Database(c.MongoDatabase)}, nil
}

func Connect(ctx context.Context, c config.Config) (*DB, error) {
	db, err := Open(ctx, c)
	if err != nil {
		return nil, err
	}
	if err := db.CheckLegacy(ctx); err != nil {
		_ = db.Client.Disconnect(ctx)
		return nil, err
	}
	if err := db.EnsureIndexes(ctx); err != nil {
		_ = db.Client.Disconnect(ctx)
		return nil, err
	}
	return db, nil
}

var BusinessIDs = map[string]string{"subscriptionEvents": "eventId", "coupons": "couponId", "products": "productId", "variants": "variantId", "warehouses": "warehouseId", "locations": "locationId", "vehicles": "vehicleId", "customers": "customerId", "orders": "orderId", "trips": "tripId", "invoices": "invoiceId", "payments": "paymentId", "stockMovements": "movementId", "users": "userId", "counters": "counterName", "stocks": "stockKey", "paymentAllocations": "allocationKey", "settlements": "tripId", "partnerCashEntries": "entryId", "suppliers": "supplierId", "purchaseOrders": "purchaseOrderId", "priceLists": "priceListId", "supplierPayments": "paymentId", "supplierReturns": "returnId", "customerReturns": "returnId", "expenses": "expenseId", "recipes": "recipeId", "productionRuns": "runId", "batches": "batchKey"}

// legacyCollections existed before business-account scoping and may still
// carry the old global unique index on their ID field.
var legacyCollections = map[string]bool{"subscriptionEvents": true, "coupons": true, "products": true, "variants": true, "warehouses": true, "locations": true, "vehicles": true, "customers": true, "orders": true, "trips": true, "invoices": true, "payments": true, "stockMovements": true, "users": true, "counters": true, "stocks": true, "paymentAllocations": true, "settlements": true, "partnerCashEntries": true}

func LegacyFilter() bson.M {
	return bson.M{"$or": bson.A{bson.M{"accountId": bson.M{"$exists": false}}, bson.M{"accountId": ""}, bson.M{"accountId": nil}}}
}
func (d *DB) CheckLegacy(ctx context.Context) error {
	for col := range BusinessIDs {
		n, err := d.Mongo.Collection(col).CountDocuments(ctx, LegacyFilter(), options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("legacy data has no business ownership; stop the old application and run go run ./cmd/migrate-account -business-name <name> before starting this version")
		}
	}
	return nil
}

func (d *DB) WithTx(ctx context.Context, fn func(mongo.SessionContext) error) error {
	session, err := d.Client.StartSession()
	if err != nil {
		return err
	}
	defer session.EndSession(ctx)
	opts := options.Transaction().SetReadConcern(readconcern.Snapshot()).SetWriteConcern(writeconcern.Majority()).SetReadPreference(readpref.Primary())
	// First use of a newly named counter or stock row can race on its unique
	// index. Retry the whole aborted transaction, never an individual write.
	for attempt := 0; attempt < 5; attempt++ {
		_, err = session.WithTransaction(ctx, func(sc mongo.SessionContext) (interface{}, error) { return nil, fn(sc) }, opts)
		if !mongo.IsDuplicateKeyError(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

func (d *DB) PrepareIdentityIndexes(ctx context.Context) error {
	for collection, field := range map[string]string{"accounts": "accountId", "platformCounters": "counterName"} {
		_, err := d.Mongo.Collection(collection).Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: field, Value: 1}}, Options: options.Index().SetUnique(true).SetName(field + "_1")})
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) EnsureIndexes(ctx context.Context) error {
	// Index specs are collected and created with one createIndexes call per
	// collection. On a remote cluster each call is a network round trip, so
	// batching keeps startup fast as collections are added. Existing indexes
	// with the same name and options are a no-op.
	pending := map[string][]mongo.IndexModel{}
	order := []string{}
	add := func(col string, m mongo.IndexModel) {
		if _, ok := pending[col]; !ok {
			order = append(order, col)
		}
		pending[col] = append(pending[col], m)
	}
	unique := func(col string, keys bson.D, name string, partial bson.M) {
		opts := options.Index().SetUnique(true).SetName(name)
		if partial != nil {
			opts.SetPartialFilterExpression(partial)
		}
		add(col, mongo.IndexModel{Keys: keys, Options: opts})
	}
	unique("accounts", bson.D{{Key: "accountId", Value: 1}}, "accountId_1", nil)
	unique("platformCounters", bson.D{{Key: "counterName", Value: 1}}, "counterName_1", nil)
	for col, field := range map[string]string{"platformPlans": "planId", "platformEvents": "eventId", "subscriptionBills": "billId", "subscriptionPayments": "paymentId", "subscriptionCoupons": "couponId"} {
		unique(col, bson.D{{Key: field, Value: 1}}, field+"_1", nil)
	}
	for col, field := range BusinessIDs {
		unique(col, bson.D{{Key: "accountId", Value: 1}, {Key: field, Value: 1}}, "account_"+field, nil)
	}
	unique("subscriptionCoupons", bson.D{{Key: "code", Value: 1}}, "subscription_coupon_code", nil)
	unique("subscriptionPayments", bson.D{{Key: "requestId", Value: 1}}, "subscription_payment_request", nil)
	unique("subscriptionBills", bson.D{{Key: "accountId", Value: 1}, {Key: "subscriptionId", Value: 1}, {Key: "cycle", Value: 1}}, "subscription_bill_cycle", nil)
	for _, col := range []string{"subscriptionPayments", "subscriptionBills"} {
		add(col, mongo.IndexModel{Keys: bson.D{{Key: "accountId", Value: 1}, {Key: "createdAt", Value: -1}}})
	}
	unique("coupons", bson.D{{Key: "accountId", Value: 1}, {Key: "code", Value: 1}}, "account_coupon_code", nil)
	unique("users", bson.D{{Key: "username", Value: 1}}, "username_1", nil)
	unique("users", bson.D{{Key: "email", Value: 1}}, "email_unique", bson.M{"email": bson.M{"$type": "string"}})
	unique("stocks", bson.D{{Key: "accountId", Value: 1}, {Key: "locationId", Value: 1}, {Key: "variantId", Value: 1}}, "account_stock", nil)
	unique("partnerCashEntries", bson.D{{Key: "accountId", Value: 1}, {Key: "requestId", Value: 1}}, "account_cash_request", nil)
	unique("invoices", bson.D{{Key: "accountId", Value: 1}, {Key: "invoiceNo", Value: 1}}, "account_invoiceNo", nil)
	unique("trips", bson.D{{Key: "accountId", Value: 1}, {Key: "vehicleId", Value: 1}}, "account_vehicle_reserved", bson.M{"vehicleReserved": true})
	for col, fields := range map[string][]string{"orders": {"fulfillmentType", "pickupLocationId", "createdAt", "createdBy"}, "invoices": {"customerId", "createdAt"}, "payments": {"customerId", "tripId", "createdAt"}, "paymentAllocations": {"customerId"}, "trips": {"deliveryPartnerId", "warehouseStaffIds", "createdAt"}, "stockMovements": {"tripId", "createdAt"}, "purchaseOrders": {"status", "supplierId", "createdAt"}, "customerReturns": {"invoiceId", "customerId", "createdAt"}, "supplierReturns": {"purchaseOrderId", "supplierId"}, "supplierPayments": {"supplierId"}, "expenses": {"spentAt"}, "batches": {"variantId"}, "recipes": {"variantId"}, "productionRuns": {"createdAt"}} {
		for _, field := range fields {
			add(col, mongo.IndexModel{Keys: bson.D{{Key: "accountId", Value: 1}, {Key: field, Value: 1}}})
		}
	}
	for _, col := range order {
		if _, err := d.Mongo.Collection(col).Indexes().CreateMany(ctx, pending[col]); err != nil {
			return fmt.Errorf("create indexes on %s: %w", col, err)
		}
	}
	// Only retire the known old global constraints AFTER scoped replacements
	// exist. Document identifiers and all business records are retained.
	for col, field := range BusinessIDs {
		if !legacyCollections[col] {
			continue // created after account scoping; never had a global index
		}
		_, err := d.Mongo.Collection(col).Indexes().DropOne(ctx, field+"_1")
		if err != nil {
			var ce mongo.CommandError
			if !errors.As(err, &ce) || (ce.Code != 27 && ce.Code != 26) {
				return err
			}
		}
	}
	for col, names := range map[string][]string{"stocks": {"locationId_1_variantId_1"}, "invoices": {"invoiceNo_1"}, "trips": {"vehicleId_1"}} {
		for _, name := range names {
			_, err := d.Mongo.Collection(col).Indexes().DropOne(ctx, name)
			if err != nil {
				var ce mongo.CommandError
				if !errors.As(err, &ce) || (ce.Code != 27 && ce.Code != 26) {
					return err
				}
			}
		}
	}
	return nil
}
