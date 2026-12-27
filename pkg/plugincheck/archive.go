package plugincheck

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// runtimePackage is where the installed runtime keeps the contract index of the app build that it was published with.
const runtimePackage = "ui/node_modules/@omniviewdev/runtime"

// checkArchive packs what the builds made and verifies the archive, as ov plugin pack and verify do.
func (c *checker) checkArchive(ctx context.Context) outcome {
	if c.meta == nil {
		return notRun("plugin.yaml does not load")
	}
	switch {
	case c.meta.HasUICapabilities() && !c.uiBuilt:
		return c.unbuilt("the UI did not build")
	case c.meta.HasBackendCapabilities() && c.binaries == "":
		return c.unbuilt("the Go build did not succeed")
	}
	opts := pack.Options{
		Dir: c.dir, UI: filepath.Join(c.dir, "ui", "dist"), Out: filepath.Join(c.temp, "out"), GoEnv: goEnv(),
		SourceMaps: c.opts.SourceMaps,
	}
	if c.meta.HasBackendCapabilities() {
		opts.Binaries = c.binaries
	}
	// Packing runs programs too: the go command and the binary.
	ctx, cancel := context.WithTimeout(ctx, c.opts.timeout())
	defer cancel()
	packed, err := pack.Build(ctx, opts)
	var refused *pack.InvalidError
	var unfinished *pack.UnfinishedError
	var program *exec.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return couldNot("packing did not end within " + c.opts.timeout().String())
	case errors.As(err, &unfinished):
		return couldNot(unfinished.Why)
	case errors.As(err, &refused):
		for _, f := range refused.Findings {
			c.fail(StageArchive, f.Rule, f.File, f.Line, f.Message)
		}
		return ran
	case errors.As(err, &program):
		return couldNot(program.Name + " was not found")
	case err != nil:
		c.fail(StageArchive, RuleArchive, "", 0, c.relative(strings.TrimPrefix(err.Error(), "pack: ")))
		return ran
	}
	for _, archive := range packed.Written {
		if failed := c.verify(ctx, archive); failed != nil {
			return couldNot("the archive cannot be read: " + reason(failed))
		}
	}
	return ran
}

// unbuilt is an archive that cannot be made. When no error says why, the check could not do what was asked of it.
func (c *checker) unbuilt(why string) outcome {
	if c.anyError() {
		return notRun(why)
	}
	return couldNot(why)
}

// verify says what pack.Verify finds in the archive, keeps its facts for the comparison with an app and its sizes for
// the summary.
func (c *checker) verify(ctx context.Context, archive string) error {
	report, err := pack.Verify(ctx, pack.VerifyOptions{Archive: archive})
	if err != nil {
		return err
	}
	for _, f := range report.Findings {
		// The comparison with an app is the contract stage.
		if f.Rule != contract.RuleNoHost {
			c.report(StageArchive, f.Rule, f.Severity, f.File, f.Line, f.Message)
		}
	}
	facts, unpacked, err := readArchive(archive)
	if err != nil {
		return err
	}
	info, err := os.Stat(archive)
	if err != nil {
		return err
	}
	c.sizes = append(c.sizes, Size{Name: "archive", Packed: info.Size(), Unpacked: unpacked})
	if c.meta.HasUICapabilities() {
		size, sizeErr := uiSize(filepath.Join(c.dir, "ui", "dist"))
		if sizeErr != nil {
			return sizeErr
		}
		c.sizes = append(c.sizes, size)
	}
	c.facts = facts
	// The archive is to be of the manifest that was checked.
	var held struct {
		ManifestDigest string `json:"manifestDigest"`
	}
	sum := sha256.Sum256(c.manifest)
	if json.Unmarshal(facts, &held) == nil && held.ManifestDigest != "sha256:"+hex.EncodeToString(sum[:]) {
		c.fail(StageArchive, RuleChanged, manifestName, 0, "plugin.yaml changed while it was checked.")
	}
	return nil
}

// readArchive gives contract.json of an archive that pack wrote, and how large what it holds is.
func readArchive(path string) ([]byte, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return nil, 0, err
	}
	entries := tar.NewReader(unzipped)
	var facts []byte
	var unpacked int64
	for {
		header, nextErr := entries.Next()
		if errors.Is(nextErr, io.EOF) {
			return facts, unpacked, nil
		}
		if nextErr != nil {
			return nil, 0, nextErr
		}
		unpacked += header.Size
		if header.Name == "contract.json" {
			var readErr error
			if facts, readErr = io.ReadAll(io.LimitReader(entries, maxText)); readErr != nil {
				return nil, 0, readErr
			}
		}
	}
}

// counter counts what is written to it.
type counter int64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// uiSize is the size of the built UI: as it is, and compressed file by file.
func uiSize(dist string) (Size, error) {
	size := Size{Name: "ui"}
	files := os.DirFS(dist)
	err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		file, err := files.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		// Streamed: the build may write a file of any size beside what is packed.
		var compressed counter
		writer := gzip.NewWriter(&compressed)
		read, err := io.Copy(writer, file)
		if err = errors.Join(err, writer.Close()); err != nil {
			return err
		}
		size.Packed += int64(compressed)
		size.Unpacked += read
		return nil
	})
	return size, err
}
