package go_i2p

import (
	"strings"
	"testing"
)

// TestGenerateRouterConfigEscapesPassword covers the config-injection fix:
// an operator-set I2PControl password containing a double quote or backslash
// must not terminate the YAML double-quoted scalar early, which would make
// the router fail to parse its config.
func TestGenerateRouterConfigEscapesPassword(t *testing.T) {
	cases := []struct {
		name     string
		password string
		wantLine string
	}{
		{"plain hex", "deadbeef", `password: "deadbeef"`},
		{"embedded quote", `a"b`, `password: "a\"b"`},
		{"embedded backslash", `a\b`, `password: "a\\b"`},
		{"quote and backslash", `a\"b`, `password: "a\\\"b"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := GenerateRouterConfig(1, "172.28.0.2", tc.password, false)
			if !strings.Contains(cfg, tc.wantLine) {
				t.Errorf("config missing %q\n---\n%s", tc.wantLine, cfg)
			}
			// The raw unescaped password must not appear as a bare scalar
			// when it contains a quote (that would be the injection).
			if strings.Contains(tc.password, `"`) {
				if strings.Contains(cfg, `password: "`+tc.password+`"`) {
					t.Errorf("unescaped password leaked into scalar: %q", tc.password)
				}
			}
		})
	}
}

func TestYamlEscapeDoubleQuoted(t *testing.T) {
	if got := yamlEscapeDoubleQuoted(`a"b\c`); got != `a\"b\\c` {
		t.Errorf("escape = %q, want %q", got, `a\"b\\c`)
	}
}
