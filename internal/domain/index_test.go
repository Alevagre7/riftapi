package domain_test

import (
	"encoding/json"
	"testing"

	"github.com/xalevagre7/riftapi/internal/domain"
)

func TestIndexValue_MarshalJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		val  domain.IndexValue
		want string
	}{
		{"string", domain.StringIndexValue("Fury"), `"Fury"`},
		{"empty string", domain.StringIndexValue(""), `""`},
		{"string with quotes", domain.StringIndexValue(`A "B"`), `"A \"B\""`},
		{"int positive", domain.IntIndexValue(4), `4`},
		{"int zero", domain.IntIndexValue(0), `0`},
		{"int negative", domain.IntIndexValue(-2), `-2`},
		{"unset emits null", domain.IndexValue{}, `null`},
		{"both set prefers string", domain.IndexValue{
			StringValue: strPtr("Epic"),
			IntValue:    intPtr(7),
		}, `"Epic"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.val)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("Marshal = %s, want %s", got, tc.want)
			}
		})
	}
}

func strPtr(s string) *string { return &s }
func intPtr(n int) *int       { return &n }
