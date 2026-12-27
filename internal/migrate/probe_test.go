package migrate

import (
	"testing"

	"nshc/internal/model"
)

func TestProbeSampleBounds(t *testing.T) {
	def := false
	c := model.Collection{
		Name: "items",
		Fields: []model.Field{
			{Name: "long_min", Type: "string", Trim: true, Min: 20, Max: 50},
			{Name: "short_max", Type: "string", Trim: true, Min: 1, Max: 5},
			{Name: "optional", Type: "string", Trim: true, Min: 0, Max: 200},
			{Name: "flag", Type: "boolean", Default: &def},
		},
	}
	got := c.Sample("nshc-probe")
	if _, err := model.NormalizeFields(&c, got, false); err != nil {
		t.Fatalf("Sample failed validation: %v (got %+v)", err, got)
	}
	got2 := c.Sample("after-switch")
	if _, err := model.NormalizeFields(&c, got2, false); err != nil {
		t.Fatalf("Sample(after-switch) failed validation: %v (got %+v)", err, got2)
	}
}
