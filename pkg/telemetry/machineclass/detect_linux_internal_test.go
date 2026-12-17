//go:build linux

package machineclass

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnBatteryLinux(t *testing.T) {
	mk := func(t *testing.T, supplies map[string]map[string]string) string {
		t.Helper()
		root := t.TempDir()
		for name, files := range supplies {
			d := filepath.Join(root, name)
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
			for f, v := range files {
				if err := os.WriteFile(filepath.Join(d, f), []byte(v+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		return root
	}
	type supplies = map[string]map[string]string
	cases := []struct {
		name string
		s    map[string]map[string]string
		want bool
	}{
		{"desktop", supplies{}, false},
		{"on battery", supplies{
			"BAT0": {"type": "Battery", "status": "Discharging"}, "AC": {"type": "Mains", "online": "0"},
		}, true},
		{"charging", supplies{
			"BAT0": {"type": "Battery", "status": "Charging"}, "AC": {"type": "Mains", "online": "1"},
		}, false},
		{"full on ac", supplies{
			"BAT0": {"type": "Battery", "status": "Discharging"}, "AC": {"type": "Mains", "online": "1"},
		}, false},
		{"peripheral battery on a desktop", supplies{
			"hidpp_battery_0": {"type": "Battery", "status": "Discharging", "scope": "Device"},
		}, false},
		{"system battery with explicit scope", supplies{
			"BAT0":            {"type": "Battery", "status": "Discharging", "scope": "System"},
			"hidpp_battery_0": {"type": "Battery", "status": "Charging", "scope": "Device"},
		}, true},
	}
	for _, c := range cases {
		if got := onBatteryFrom(mk(t, c.s)); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
	if onBatteryFrom("/nonexistent") {
		t.Error("missing dir reported battery")
	}
}
