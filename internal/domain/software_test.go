package domain

import "testing"

func TestSoftware(t *testing.T) {
	for _, tc := range []struct {
		item  Software
		label string
		valid bool
	}{
		{Software{Name: "Runtime"}, "Runtime", true},
		{Software{Name: "Runtime", Version: "3.12-rc.1+build", Subtype: "Custom VM"}, "Runtime 3.12-rc.1+build", true},
		{Software{Name: " \t"}, " \t", false},
	} {
		if err := tc.item.Validate(); (err == nil) != tc.valid {
			t.Errorf("Validate(%+v) = %v", tc.item, err)
		}
		if got := tc.item.Label(); got != tc.label {
			t.Errorf("Label = %q, want %q", got, tc.label)
		}
	}
}
