package store

import (
	"testing"

	"harbor/internal/database"
)

// Every tenant collection must be either wiped by a reset or deliberately kept.
func TestResetCoversEveryTenantCollection(t *testing.T) {
	kept := map[string]bool{"users": true, "counters": true, "subscriptionEvents": true}
	wiped := map[string]bool{}
	for _, name := range ResettableCollections {
		if kept[name] {
			t.Fatalf("%s is both kept and wiped", name)
		}
		if _, ok := database.BusinessIDs[name]; !ok {
			t.Fatalf("%s is not a tenant collection", name)
		}
		wiped[name] = true
	}
	for name := range database.BusinessIDs {
		if !kept[name] && !wiped[name] {
			t.Fatalf("tenant collection %s is neither reset nor deliberately kept", name)
		}
	}
}

func TestValidateBusinessReset(t *testing.T) {
	account := BusinessAccount{BusinessProfileInput: BusinessProfileInput{BusinessName: "Arun Frozen Foods"}}
	if err := validateBusinessReset(account, BusinessResetInput{ConfirmBusinessName: "  arun frozen foods ", Reason: "Customer asked for a fresh start"}); err != nil {
		t.Fatal(err)
	}
	for _, in := range []BusinessResetInput{
		{ConfirmBusinessName: "Arun Frozen", Reason: "x"},
		{ConfirmBusinessName: "Arun Frozen Foods", Reason: "  "},
		{ConfirmBusinessName: "", Reason: "x"},
	} {
		if err := validateBusinessReset(account, in); err == nil {
			t.Fatalf("expected rejection for %+v", in)
		}
	}
}
