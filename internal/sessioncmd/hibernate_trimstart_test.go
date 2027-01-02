package sessioncmd

import "testing"

func TestHibernateTrimStart(t *testing.T) {
	cases := map[string]float64{"low": 80, "balanced": 70, "high": 60, "off": 80, "": 70}
	for sensitivity, want := range cases {
		if got := HibernateTrimStart(sensitivity); got != want {
			t.Errorf("HibernateTrimStart(%q) = %v, want %v", sensitivity, got, want)
		}
	}
}
