package pack

import (
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// compressedNames is an ELF file of two sections whose table of section names says that it is compressed.
func compressedNames(t *testing.T, order binary.ByteOrder) string {
	t.Helper()
	const header, section, compression = 64, 64, 24
	data := make([]byte, header+2*section+compression)
	copy(data, elf.ELFMAG)
	data[elf.EI_CLASS], data[elf.EI_VERSION] = byte(elf.ELFCLASS64), 1
	data[elf.EI_DATA] = byte(elf.ELFDATA2LSB)
	if order == binary.BigEndian {
		data[elf.EI_DATA] = byte(elf.ELFDATA2MSB)
	}
	order.PutUint16(data[0x10:], uint16(elf.ET_EXEC))
	order.PutUint16(data[0x12:], uint16(elf.EM_X86_64))
	order.PutUint32(data[0x14:], 1)
	order.PutUint64(data[0x28:], header) // The section table.
	order.PutUint16(data[0x34:], header)
	order.PutUint16(data[0x3a:], section)
	order.PutUint16(data[0x3c:], 2)
	order.PutUint16(data[0x3e:], 1) // The section of names.
	names := data[header+section:]
	order.PutUint32(names[4:], uint32(elf.SHT_STRTAB))
	order.PutUint64(names[8:], uint64(elf.SHF_COMPRESSED))
	order.PutUint64(names[24:], header+2*section)
	order.PutUint64(names[32:], compression)
	// The compression header claims a table of a terabyte.
	chdr := data[header+2*section:]
	order.PutUint32(chdr, uint32(elf.COMPRESS_ZLIB))
	order.PutUint64(chdr[8:], 1<<40)
	path := filepath.Join(t.TempDir(), "plugin")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

// A compressed table of section names is inflated by the reader of ELF to whatever size it claims: it is not read.
func TestACompressedSectionNameTableIsNotInflated(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		_, err := guardedBuildInfo(compressedNames(t, order))
		require.ErrorContains(t, err, "compressed")
	}
}

// Build reads binaries that its author made or was handed, so it reads them as Verify does.
func TestBuildReadsBuildInfoWithTheGuardedReader(t *testing.T) {
	var options Options
	options.defaultTools()
	_, err := options.tools.BuildInfo(compressedNames(t, binary.LittleEndian))
	require.ErrorIs(t, err, errCompressedNames)
}
