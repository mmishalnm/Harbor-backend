package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"harbor/internal/apperr"
)

// Recipe (bill of materials): OutputQuantity units of VariantID are made from
// Materials. One recipe per finished variant.
type Recipe struct {
	Base           `bson:",inline"`
	RecipeID       string `json:"recipeId" bson:"recipeId"`
	VariantID      string `json:"variantId" bson:"variantId"`
	OutputQuantity int64  `json:"outputQuantity" bson:"outputQuantity"`
	Materials      []Item `json:"materials" bson:"materials"`
	Notes          string `json:"notes" bson:"notes"`
}
type RecipeInput struct {
	OutputQuantity int64  `json:"outputQuantity"`
	Materials      []Item `json:"materials"`
	Notes          string `json:"notes"`
}

func (s *Store) SaveRecipe(ctx context.Context, a Actor, variantID string, in RecipeInput) (Recipe, error) {
	var out Recipe
	if in.OutputQuantity < 1 || in.OutputQuantity > 1000000 {
		return out, apperr.Validation("outputQuantity must be between 1 and 1,000,000")
	}
	if err := validItems(in.Materials, false); err != nil {
		return out, err
	}
	if err := validText(in.Notes); err != nil {
		return out, err
	}
	for _, m := range in.Materials {
		if m.VariantID == variantID {
			return out, apperr.Validation("An item cannot be a material of itself")
		}
	}
	err := s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, _ Actor) error {
		var v Variant
		if err := s.lock(sc, "variants", "variantId", variantID, &v); err != nil {
			return err
		}
		for _, m := range in.Materials {
			var mv Variant
			if err := s.find(sc, "variants", "variantId", m.VariantID, &mv); err != nil {
				return err
			}
		}
		existing, err := readAll[Recipe](sc, s.col("recipes"), bson.M{"variantId": variantID, "isActive": true}, bson.D{})
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			out = existing[0]
			out.OutputQuantity, out.Materials, out.Notes, out.UpdatedAt = in.OutputQuantity, in.Materials, strings.TrimSpace(in.Notes), s.now().UTC()
			return s.update(sc, "recipes", "recipeId", out.RecipeID, bson.M{"outputQuantity": out.OutputQuantity, "materials": out.Materials, "notes": out.Notes})
		}
		id, err := s.next(sc, "recipe", "RCP-")
		if err != nil {
			return err
		}
		out = Recipe{Base: s.base(), RecipeID: id, VariantID: variantID, OutputQuantity: in.OutputQuantity, Materials: in.Materials, Notes: strings.TrimSpace(in.Notes)}
		return insert(sc, s.col("recipes"), out)
	})
	return out, err
}

type ProductionRunMaterial struct {
	VariantID string  `json:"variantId" bson:"variantId"`
	Name      string  `json:"name" bson:"name"`
	Quantity  int64   `json:"quantity" bson:"quantity"`
	UnitCost  float64 `json:"unitCost" bson:"unitCost"`
	Amount    float64 `json:"amount" bson:"amount"`
}
type ProductionRun struct {
	RunID        string                  `json:"runId" bson:"runId"`
	VariantID    string                  `json:"variantId" bson:"variantId"`
	Name         string                  `json:"name" bson:"name"`
	Quantity     int64                   `json:"quantity" bson:"quantity"`
	LocationID   string                  `json:"locationId" bson:"locationId"`
	Materials    []ProductionRunMaterial `json:"materials" bson:"materials"`
	MaterialCost float64                 `json:"materialCost" bson:"materialCost"`
	ExtraCost    float64                 `json:"extraCost" bson:"extraCost"`
	TotalCost    float64                 `json:"totalCost" bson:"totalCost"`
	UnitCost     float64                 `json:"unitCost" bson:"unitCost"`
	BatchNo      string                  `json:"batchNo,omitempty" bson:"batchNo,omitempty"`
	ExpiryDate   string                  `json:"expiryDate,omitempty" bson:"expiryDate,omitempty"`
	Notes        string                  `json:"notes" bson:"notes"`
	CreatedBy    string                  `json:"createdBy" bson:"createdBy"`
	CreatedAt    time.Time               `json:"createdAt" bson:"createdAt"`
}
type ProductionRunInput struct {
	VariantID  string  `json:"variantId"`
	Quantity   int64   `json:"quantity"`
	LocationID string  `json:"locationId"`
	ExtraCost  float64 `json:"extraCost"`
	BatchNo    string  `json:"batchNo"`
	ExpiryDate string  `json:"expiryDate"`
	Notes      string  `json:"notes"`
}

// RecipeNeeds scales recipe materials to a production quantity that must be
// a whole number of recipe batches.
func RecipeNeeds(r Recipe, quantity int64) ([]Item, error) {
	if quantity < 1 || quantity > 1000000 {
		return nil, apperr.Validation("quantity must be between 1 and 1,000,000")
	}
	if quantity%r.OutputQuantity != 0 {
		return nil, apperr.Validation(fmt.Sprintf("This recipe makes %d units per batch; produce a multiple of %d", r.OutputQuantity, r.OutputQuantity))
	}
	batches := quantity / r.OutputQuantity
	out := []Item{}
	for _, m := range r.Materials {
		out = append(out, Item{m.VariantID, m.Quantity * batches})
	}
	return out, nil
}

// RunProduction consumes recipe materials and adds finished goods at one
// location in a single transaction. The finished goods cost (materials at
// their average cost + extra cost such as labour or power) re-averages the
// finished variant's cost.
func (s *Store) RunProduction(ctx context.Context, a Actor, in ProductionRunInput) (ProductionRun, error) {
	var out ProductionRun
	if err := validMoney(in.ExtraCost, true); err != nil {
		return out, err
	}
	if err := validText(in.Notes); err != nil {
		return out, err
	}
	batch, err := batchesByVariant([]BatchInput{{VariantID: in.VariantID, BatchNo: in.BatchNo, ExpiryDate: in.ExpiryDate}})
	if err != nil {
		return out, err
	}
	err = s.tx(ctx, a, []string{Admin, Manager}, func(sc mongo.SessionContext, a Actor) error {
		if _, err := s.storage(sc, in.LocationID); err != nil {
			return err
		}
		recipes, err := readAll[Recipe](sc, s.col("recipes"), bson.M{"variantId": in.VariantID, "isActive": true}, bson.D{})
		if err != nil {
			return err
		}
		if len(recipes) == 0 {
			return apperr.Conflict("RECIPE_REQUIRED", "Set up the recipe (materials) for this item before producing it")
		}
		needs, err := RecipeNeeds(recipes[0], in.Quantity)
		if err != nil {
			return err
		}
		var finished Variant
		if err := s.lock(sc, "variants", "variantId", in.VariantID, &finished); err != nil {
			return err
		}
		id, err := s.next(sc, "productionRun", "PRD-")
		if err != nil {
			return err
		}
		out = ProductionRun{RunID: id, VariantID: in.VariantID, Name: finished.Name, Quantity: in.Quantity, LocationID: in.LocationID, Materials: []ProductionRunMaterial{}, BatchNo: in.BatchNo, ExpiryDate: in.ExpiryDate, Notes: strings.TrimSpace(in.Notes), CreatedBy: a.UserID, CreatedAt: s.now().UTC()}
		var material int64
		for _, n := range needs {
			var mv Variant
			if err := s.find(sc, "variants", "variantId", n.VariantID, &mv); err != nil {
				return err
			}
			if _, err := s.move(sc, a, n.VariantID, n.Quantity, in.LocationID, "", "productionConsume", id, "", "Production "+id); err != nil {
				if apperr.Public(err).Code == "INSUFFICIENT_STOCK" {
					return apperr.Conflict("INSUFFICIENT_STOCK", fmt.Sprintf("Not enough %s at this location: %d needed", mv.Name, n.Quantity))
				}
				return err
			}
			amount := cents(mv.CostPrice) * n.Quantity
			material += amount
			out.Materials = append(out.Materials, ProductionRunMaterial{n.VariantID, mv.Name, n.Quantity, mv.CostPrice, money(amount)})
		}
		total := material + cents(in.ExtraCost)
		out.MaterialCost, out.ExtraCost, out.TotalCost = money(material), RoundMoney(in.ExtraCost), money(total)
		out.UnitCost = money((total + in.Quantity/2) / in.Quantity)
		onHand, err := s.variantOnHand(sc, in.VariantID)
		if err != nil {
			return err
		}
		if _, err := s.move(sc, a, in.VariantID, in.Quantity, "", in.LocationID, "productionOutput", id, "", "Production "+id); err != nil {
			return err
		}
		if err := s.update(sc, "variants", "variantId", in.VariantID, bson.M{"costPrice": WeightedAverageCost(onHand, finished.CostPrice, in.Quantity, out.UnitCost)}); err != nil {
			return err
		}
		if b, ok := batch[in.VariantID]; ok {
			if err := s.recordBatch(sc, in.VariantID, b, in.Quantity, "production", id); err != nil {
				return err
			}
		}
		return insert(sc, s.col("productionRuns"), out)
	})
	return out, err
}
