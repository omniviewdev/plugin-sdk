package pack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
)

// buildInfoReader reads the Go build info of a binary without running it.
type buildInfoReader func(path string) (*debug.BuildInfo, error)

// Module is the SDK module that a plugin's source builds against.
type Module struct {
	Dir     string `json:"Dir"`
	Version string `json:"Version"`
	Sum     string `json:"Sum"`
}

type moduleFinder func(ctx context.Context, dir string) (Module, error)

// describer gives what a binary prints of itself.
type describer func(ctx context.Context, binary string) ([]byte, error)

// findModule asks the Go command of the author which SDK module the source in dir builds against.
func findModule(ctx context.Context, dir string, env ...string) (Module, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-m", "-json", sdkPath)
	cmd.Dir = dir
	// Nothing is downloaded: the module that built the binaries is in the cache.
	cmd.Env = append(append(os.Environ(), env...), "GOPROXY=off", "GONOPROXY=none")
	var stdout bytes.Buffer
	cmd.Stdout, cmd.WaitDelay = &stdout, pipeDeadline
	// The go command and whatever it starts end with the context.
	err := childproc.Run(cmd)
	out := stdout.Bytes()
	if err != nil {
		return Module{}, vendored(dir, fmt.Errorf("pack: go list cannot find %s in the source: %w", sdkPath, err))
	}
	var found struct {
		Dir     string  `json:"Dir"`
		Version string  `json:"Version"`
		Sum     string  `json:"Sum"`
		Replace *Module `json:"Replace"`
	}
	if err = json.Unmarshal(out, &found); err != nil {
		return Module{}, fmt.Errorf("pack: go list: %w", err)
	}
	result := Module{Dir: found.Dir, Version: found.Version, Sum: found.Sum}
	if replace := found.Replace; replace != nil {
		result = Module{Dir: replace.Dir, Version: replace.Version, Sum: replace.Sum}
	}
	if result.Version == "" {
		result.Version = develSDK
	}
	// Beside a vendor folder go list names the module and not its folder.
	if result.Dir == "" {
		return Module{}, vendored(dir, fmt.Errorf("pack: go list names no folder for %s", sdkPath))
	}
	return result, nil
}

// vendored is err, or what to do when the source has a vendor folder, which is why go list could not answer.
func vendored(dir string, err error) error {
	if info, unread := os.Stat(filepath.Join(dir, "vendor")); unread != nil || !info.IsDir() {
		return err
	}
	return fmt.Errorf("pack: the source has a vendor folder, with which go list cannot say where %s is; pack from "+
		"a source without it: %w", sdkPath, err)
}

const (
	sdkPath = "github.com/omniviewdev/plugin-sdk"
	// develSDK is the SDK version of a build against a local copy of the module.
	develSDK = "(devel)"
)

// buildRecord is what a binary's Go build info says of its build.
type buildRecord struct {
	sdk, sum, goVersion, goos, goarch string
}

// recordOf reads the build info of the binary of the platform, <os>_<arch>. A binary that does not link the SDK, or
// that was built for another platform, is refused.
func recordOf(info *debug.BuildInfo, platform string) (buildRecord, error) {
	record := buildRecord{sdk: "", sum: "", goVersion: info.GoVersion, goos: "", goarch: ""}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			record.goos = setting.Value
		case "GOARCH":
			record.goarch = setting.Value
		}
	}
	if built := record.goos + "_" + record.goarch; built != platform {
		return buildRecord{}, fmt.Errorf("pack: the binary of %s was built for %q", platform, built)
	}
	for _, module := range info.Deps {
		if module.Path != sdkPath {
			continue
		}
		record.sdk, record.sum = module.Version, module.Sum
		if module.Replace != nil {
			// A replacement by a module has its version; one by a folder has none.
			record.sdk, record.sum = module.Replace.Version, module.Replace.Sum
			if record.sdk == "" {
				record.sdk = develSDK
			}
		}
		return record, nil
	}
	return buildRecord{}, fmt.Errorf("pack: the binary of %s does not link %s", platform, sdkPath)
}

// oneBuild refuses binaries that were not built from one SDK module by one Go version.
func oneBuild(records []buildRecord) error {
	for _, record := range records {
		switch first := records[0]; {
		case record.sdk != first.sdk || record.sum != first.sum:
			return errors.New("pack: the binaries link two versions of the SDK")
		case record.goVersion != first.goVersion:
			return errors.New("pack: the binaries were built by two Go versions")
		}
	}
	return nil
}
