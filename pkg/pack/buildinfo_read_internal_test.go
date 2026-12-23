package pack

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// inlineInfo is a build info blob as the linker writes one.
func inlineInfo(version, module string) []byte {
	blob := append([]byte("\xff Go buildinf:"), 8, 2)
	blob = append(blob, make([]byte, 16)...)
	for _, text := range []string{version, strings.Repeat("x", 16) + module + strings.Repeat("y", 16)} {
		blob = binary.AppendUvarint(blob, uint64(len(text)))
		blob = append(blob, text...)
	}
	return blob
}

// elfWith is an ELF file whose section of build info holds blob, with extra sections that share one long name.
func elfWith(t *testing.T, blob []byte, extra, nameBytes int) string {
	t.Helper()
	// One program header, which loads the whole file at its offsets, and then the sections.
	const header, section, table = 64, 64, 128
	names := []byte("\x00.go.buildinfo\x00" + strings.Repeat("a", nameBytes) + "\x00")
	count := 3 + extra
	namesAt := table + count*section
	blobAt := (namesAt + len(names) + 15) &^ 15
	data := make([]byte, blobAt+len(blob))
	copy(data, elf.ELFMAG)
	data[elf.EI_CLASS], data[elf.EI_DATA], data[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), 1
	order := binary.LittleEndian
	order.PutUint16(data[0x10:], uint16(elf.ET_EXEC))
	order.PutUint16(data[0x12:], uint16(elf.EM_X86_64))
	order.PutUint32(data[0x14:], 1)
	order.PutUint64(data[0x20:], header)
	order.PutUint16(data[0x36:], 56)
	order.PutUint16(data[0x38:], 1)
	load := data[header:]
	order.PutUint32(load, uint32(elf.PT_LOAD))
	order.PutUint32(load[4:], uint32(elf.PF_R|elf.PF_W))
	order.PutUint64(load[32:], uint64(len(data)))
	order.PutUint64(load[40:], uint64(len(data)))
	order.PutUint64(data[0x28:], table)
	order.PutUint16(data[0x34:], header)
	order.PutUint16(data[0x3a:], section)
	order.PutUint16(data[0x3c:], uint16(count))
	order.PutUint16(data[0x3e:], 1)
	put := func(i int, name uint32, kind elf.SectionType, at, size int) {
		s := data[table+i*section:]
		order.PutUint32(s, name)
		order.PutUint32(s[4:], uint32(kind))
		order.PutUint64(s[16:], uint64(at))
		order.PutUint64(s[24:], uint64(at))
		order.PutUint64(s[32:], uint64(size))
	}
	put(1, 0, elf.SHT_STRTAB, namesAt, len(names))
	put(2, 1, elf.SHT_PROGBITS, blobAt, len(blob))
	for i := 3; i < count; i++ {
		put(i, uint32(len("\x00.go.buildinfo\x00")), elf.SHT_PROGBITS, 0, 0)
	}
	copy(data[namesAt:], names)
	copy(data[blobAt:], blob)
	path := filepath.Join(t.TempDir(), "plugin")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

const module = "path\texample.com/p\nmod\texample.com/p\t(devel)\t\nbuild\tGOOS=linux\n"

// A table's entries may all name the same bytes: nothing is kept of an entry, so the file does not decide what the
// reader allocates. The bound is eight times under what keeping each name would take.
func TestNothingIsKeptOfATableEntry(t *testing.T) {
	const sections, nameBytes = 2000, 64 << 10
	path := elfWith(t, inlineInfo("go1.27.0", module), sections, nameBytes)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	info, err := guardedBuildInfo(path)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Equal(t, "go1.27.0", info.GoVersion)
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(sections*nameBytes/8))
}

func TestTheStringsOfABuildInfoAreBounded(t *testing.T) {
	for name, path := range map[string]string{
		"version": elfWith(t, inlineInfo(strings.Repeat("g", 1<<10), module), 0, 1),
		"modules": elfWith(t, inlineInfo("go1.27.0", module+strings.Repeat("build\ta=b\n", 1<<18)), 0, 1),
	} {
		_, err := guardedBuildInfo(path)
		require.Error(t, err, name)
	}
}

// Deep names have many folders each: the check of names holds nothing for each folder.
func TestTheCheckOfNamesKeepsNothingForEachFolder(t *testing.T) {
	const names, depth = 200, 500
	members := make([]Member, names)
	for i := range members {
		members[i] = Member{Name: "d" + strconv.Itoa(i) + strings.Repeat("/a", depth)}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	require.NoError(t, checkNames(members))
	runtime.ReadMemStats(&after)
	// One entry for each folder would be a hundred thousand of them.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(names*depth*4))
}

// What the reader gives of a binary of each system is what debug/buildinfo gives of it.
func TestTheReaderAgreesWithTheToolchain(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	source := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(source, "go.mod"), []byte("module example.com/p\n\ngo 1.25\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(source, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600))
	for _, platform := range []string{"linux/amd64", "linux/386", "windows/amd64", "darwin/arm64"} {
		goos, goarch, _ := strings.Cut(platform, "/")
		for _, flags := range []string{"", "-s -w"} {
			out := filepath.Join(t.TempDir(), "p")
			cmd := exec.CommandContext(context.Background(), "go", "build", "-ldflags", flags, "-o", out, ".")
			cmd.Dir = source
			cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off",
				"GOFLAGS=", "GOTOOLCHAIN=local")
			var output bytes.Buffer
			cmd.Stderr = &output
			require.NoError(t, cmd.Run(), output.String())
			want, err := buildinfo.ReadFile(out)
			require.NoError(t, err)
			got, err := guardedBuildInfo(out)
			require.NoError(t, err, platform)
			require.Equal(t, want, got, platform)
		}
	}
}
