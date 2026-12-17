package privacy_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestResolveLevel(t *testing.T) {
	capErr := &privacy.MachinePolicy{TelemetryLevel: privacy.LevelError}
	cases := []struct {
		name   string
		user   privacy.Level
		policy *privacy.MachinePolicy
		env    map[string]string
		want   privacy.Level
	}{
		{"default", "", nil, nil, privacy.LevelLocal},
		{"invalid user", "bogus", nil, nil, privacy.LevelLocal},
		{"user all", privacy.LevelAll, nil, nil, privacy.LevelAll},
		{"policy caps", privacy.LevelAll, capErr, nil, privacy.LevelError},
		{"policy above user", privacy.LevelCrash, capErr, nil, privacy.LevelCrash},
		{"policy off", privacy.LevelAll, &privacy.MachinePolicy{TelemetryLevel: privacy.LevelOff}, nil, privacy.LevelOff},
		{"env off", privacy.LevelAll, nil, map[string]string{"OMNIVIEW_TELEMETRY": "OFF"}, privacy.LevelOff},
		{"dnt", privacy.LevelAll, nil, map[string]string{"DO_NOT_TRACK": "1"}, privacy.LevelOff},
		{"dnt zero", privacy.LevelAll, nil, map[string]string{"DO_NOT_TRACK": "0"}, privacy.LevelAll},
		{"dnt false", privacy.LevelAll, nil, map[string]string{"DO_NOT_TRACK": "false"}, privacy.LevelAll},
	}
	for _, c := range cases {
		if got := privacy.ResolveLevel(c.user, c.policy, env(c.env)); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestParseLevel(t *testing.T) {
	if l, err := privacy.ParseLevel(" All "); err != nil || l != privacy.LevelAll {
		t.Errorf("got %v %v", l, err)
	}
	if _, err := privacy.ParseLevel("verbose"); err == nil {
		t.Error("accepted bogus level")
	}
	if !privacy.LevelAll.AtLeast(privacy.LevelError) || privacy.LevelCrash.AtLeast(privacy.LevelError) {
		t.Error("AtLeast wrong")
	}
}

func TestMachinePolicyFile(t *testing.T) {
	dir := t.TempDir()
	if p, err := privacy.LoadMachinePolicy(filepath.Join(dir, "none.json")); p != nil || err != nil {
		t.Errorf("missing file: %v %v", p, err)
	}
	path := filepath.Join(dir, "policy.json")
	writePolicy := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePolicy(`{"telemetryLevel":"crash","endpoint":"https://ingest.corp.example"}`)
	p, err := privacy.LoadMachinePolicy(path)
	if err != nil || p.TelemetryLevel != privacy.LevelCrash || p.Endpoint == "" {
		t.Fatalf("%+v %v", p, err)
	}
	writePolicy(`{"telemetryLevel":"max"}`)
	if _, err = privacy.LoadMachinePolicy(path); err == nil {
		t.Error("invalid level accepted")
	}
	if privacy.MachinePolicyPath() == "" {
		t.Error("empty policy path")
	}
}
