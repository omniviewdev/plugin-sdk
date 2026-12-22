package visuals_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

// swapped is a bundle whose files are not the ones it described: Stat answers from before and Open from after, as
// when a file is replaced between the two.
type swapped struct{ before, after fstest.MapFS }

func (s swapped) Stat(name string) (fs.FileInfo, error) { return s.before.Stat(name) }

func (s swapped) Open(name string) (fs.File, error) { return s.after.Open(name) }

func TestAFileIsCheckedAsItIsOpened(t *testing.T) {
	doc := []byte(packJSON("fixture/icons", ""))
	before := fstest.MapFS{packPath: {Data: doc}}
	pipe := &fstest.MapFile{Data: doc, Mode: fs.ModeNamedPipe}
	big := &fstest.MapFile{Data: append(doc, make([]byte, 4<<20)...)}
	for message, after := range map[string]*fstest.MapFile{
		"is not a regular file":   pipe,
		"is larger than 4096 KiB": big,
	} {
		_, err := visuals.ParsePack("fixture", swapped{before: before, after: fstest.MapFS{packPath: after}}, packPath)
		require.EqualError(t, err, "pack visuals/pack.json: visuals/pack.json "+message)
	}
}

// unopenable says that its file is a pipe, and fails the test that opens it: opening one waits for a writer.
type unopenable struct {
	t     *testing.T
	files fstest.MapFS
}

func (u unopenable) Stat(name string) (fs.FileInfo, error) { return u.files.Stat(name) }

func (u unopenable) Open(string) (fs.File, error) {
	u.t.Error("opened a pipe")
	return nil, fs.ErrPermission
}

func TestAPipeIsNotOpened(t *testing.T) {
	files := fstest.MapFS{packPath: {Mode: fs.ModeNamedPipe}}
	_, err := visuals.ParsePack("fixture", unopenable{t: t, files: files}, packPath)
	require.EqualError(t, err, "pack visuals/pack.json: visuals/pack.json is not a regular file")
}

// An os.Root keeps a link inside its folder, so neither a pack nor its artwork is read from outside the bundle.
func TestALinkThatLeavesTheBundleIsNotFollowed(t *testing.T) {
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.svg"), []byte(svg), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "pack.json"), []byte(packJSON("fixture/out", "")), 0o600))

	bundle := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(bundle, "visuals"), 0o700))
	pack := packJSON("fixture/icons", `,"assets":[{"id":"logo","file":"logo.svg","mode":"mask"}]`)
	require.NoError(t, os.WriteFile(filepath.Join(bundle, packPath), []byte(pack), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret.svg"), filepath.Join(bundle, "visuals", "logo.svg")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "pack.json"), filepath.Join(bundle, "visuals", "out.json")))

	root, err := os.OpenRoot(bundle)
	require.NoError(t, err)
	defer root.Close()
	fsys := root.FS()
	_, err = visuals.ParsePack("fixture", fsys, packPath)
	require.EqualError(t, err, `pack visuals/pack.json: asset "logo": visuals/logo.svg cannot be read`)
	_, err = visuals.ParsePack("fixture", fsys, "visuals/out.json")
	require.EqualError(t, err, "pack visuals/out.json: visuals/out.json cannot be read")
}
