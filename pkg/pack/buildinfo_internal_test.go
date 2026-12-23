package pack

import (
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"
)

func info(goos, goarch string, sdk *debug.Module) *debug.BuildInfo {
	out := &debug.BuildInfo{
		GoVersion: "go1.26.0",
		Settings:  []debug.BuildSetting{{Key: "GOOS", Value: goos}, {Key: "GOARCH", Value: goarch}},
		Deps:      []*debug.Module{{Path: "example.com/other", Version: "v1.0.0"}},
	}
	if sdk != nil {
		out.Deps = append(out.Deps, sdk)
	}
	return out
}

func sdkModule(sum string) *debug.Module {
	return &debug.Module{Path: sdkPath, Version: "v0.65.0", Sum: sum}
}

func TestTheBuildRecordOfABinary(t *testing.T) {
	got, err := recordOf(info("linux", "amd64", sdkModule("h1:a")), "linux_amd64")
	require.NoError(t, err)
	require.Equal(t, buildRecord{sdk: "v0.65.0", sum: "h1:a", goVersion: "go1.26.0", goos: "linux", goarch: "amd64"}, got)

	replaced := sdkModule("")
	replaced.Replace = &debug.Module{Path: "../plugin-sdk"}
	got, err = recordOf(info("linux", "amd64", replaced), "linux_amd64")
	require.NoError(t, err)
	require.Equal(t, "(devel)", got.sdk)

	for name, c := range map[string]*debug.BuildInfo{
		"no SDK":         info("linux", "amd64", nil),
		"another arch":   info("linux", "arm64", sdkModule("h1:a")),
		"another system": info("darwin", "amd64", sdkModule("h1:a")),
	} {
		_, err = recordOf(c, "linux_amd64")
		require.Error(t, err, name)
	}
}

func TestEveryBinaryIsOfOneBuild(t *testing.T) {
	one := buildRecord{sdk: "v0.65.0", sum: "h1:a", goVersion: "go1.26.0", goos: "linux", goarch: "amd64"}
	other := one
	other.goos, other.goarch = "darwin", "arm64"
	require.NoError(t, oneBuild([]buildRecord{one, other}))
	for name, change := range map[string]func(*buildRecord){
		"two SDK versions": func(r *buildRecord) { r.sdk = "v0.64.0" },
		"two module sums":  func(r *buildRecord) { r.sum = "h1:b" },
		"two Go versions":  func(r *buildRecord) { r.goVersion = "go1.27.0" },
	} {
		changed := other
		change(&changed)
		require.Error(t, oneBuild([]buildRecord{one, changed}), name)
	}
}
