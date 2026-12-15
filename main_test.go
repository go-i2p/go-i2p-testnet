package main

import "testing"

// resolveFloodfillMode is the new CLI wiring that lets `add <type> [mode]`
// choose a router's floodfill role. These cases cover the three behaviors the
// wiring introduces: an explicit token wins, absence falls back to the
// TESTNET_FLOODFILL default, and a malformed token is an error.
func TestResolveFloodfillMode(t *testing.T) {
	t.Setenv("TESTNET_FLOODFILL", "")

	cases := []struct {
		name    string
		parts   []string
		env     string
		want    bool
		wantErr bool
	}{
		{"explicit on", []string{"add", "i2pd_router", "on"}, "", true, false},
		{"explicit off", []string{"add", "goi2p_router", "off"}, "", false, false},
		{"explicit floodfill spelling", []string{"add", "i2pd_router", "floodfill"}, "", true, false},
		{"no token, env unset defaults off", []string{"add", "i2pd_router"}, "", false, false},
		{"no token, env on", []string{"add", "i2pd_router"}, "on", true, false},
		{"explicit token overrides env", []string{"add", "i2pd_router", "off"}, "on", false, false},
		{"malformed token errors", []string{"add", "i2pd_router", "maybe"}, "", false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TESTNET_FLOODFILL", tc.env)
			got, err := resolveFloodfillMode(tc.parts)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got mode %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("mode = %v, want %v", got, tc.want)
			}
		})
	}
}
