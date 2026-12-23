package pack

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"runtime/debug"
)

// A binary that anyone may have made is not given to the readers of debug/elf, debug/pe and debug/macho: they keep a
// copy for each entry of a table, and entries may name the same bytes, so a small file makes them hold any number of
// gigabytes. This reader takes fixed-size headers one at a time, up to the counts below, keeps no name, symbol or
// relocation, and finds the build info that the Go linker wrote. It reads ELF, PE and Mach-O of one architecture as the
// Go toolchain links them: an ELF file with no .go.buildinfo section and a Mach-O file with no __go_buildinfo section
// are not read, nor is the form of build info that Go wrote before 1.18.

const (
	commandHeader   = 8
	maxSections     = 4096
	maxLoadCommands = 4096
	// The most bytes of the Go version and of the module lines of a build info.
	maxVersionBytes = 128
	maxModuleBytes  = 1 << 20
)

var (
	errNotProgram      = errors.New("pack: the file is not a program whose build info is read")
	errCompressedNames = errors.New("pack: the program's table of section names is compressed")
)

// guardedBuildInfo is buildinfo.ReadFile for a binary that anyone may have made.
func guardedBuildInfo(path string) (*debug.BuildInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := boundedBuildInfo(file)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	return info, nil
}

func boundedBuildInfo(file *os.File) (*debug.BuildInfo, error) {
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	at, size, err := dataRegion(programReader{file: file, order: binary.LittleEndian})
	if err != nil {
		return nil, err
	}
	end := uint64(max(stat.Size(), 0))
	if at >= end {
		return nil, errNotProgram
	}
	start, err := findInfo(file, at, min(size, end-at))
	if err != nil {
		return nil, err
	}
	return parseInfo(io.NewSectionReader(file, start, stat.Size()-start))
}

// programReader reads the fixed-size structures of a program file.
type programReader struct {
	file  io.ReaderAt
	order binary.ByteOrder
}

func (r programReader) read(at uint64, into any) error {
	if at > math.MaxInt64 {
		return errNotProgram
	}
	if binary.Read(io.NewSectionReader(r.file, int64(at), int64(binary.Size(into))), r.order, into) != nil {
		return errNotProgram
	}
	return nil
}

// dataRegion is where in the file the build info is looked for.
func dataRegion(r programReader) (uint64, uint64, error) {
	var magic [4]byte
	if err := r.read(0, &magic); err != nil {
		return 0, 0, err
	}
	if string(magic[:]) == elf.ELFMAG {
		return elfRegion(r)
	}
	if string(magic[:2]) == "MZ" {
		return peRegion(r)
	}
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		if number := order.Uint32(magic[:]); number == macho.Magic32 || number == macho.Magic64 {
			r.order = order
			return machoRegion(r, number == macho.Magic64)
		}
	}
	return 0, 0, errNotProgram
}

// elfSection is what of a section header the reader takes.
type elfSection struct {
	name             uint32
	kind             elf.SectionType
	flags, at, bytes uint64
	link             uint32
}

// elfTable is the section table of an ELF file.
type elfTable struct {
	at, entry    uint64
	count, names uint64
	section      func(at uint64) (elfSection, error)
}

func elfSections(r *programReader) (elfTable, error) {
	var ident [elf.EI_NIDENT]byte
	none := elfTable{}
	if err := r.read(0, &ident); err != nil {
		return none, err
	}
	if elf.Data(ident[elf.EI_DATA]) == elf.ELFDATA2MSB {
		r.order = binary.BigEndian
	}
	switch elf.Class(ident[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		var header elf.Header32
		err := r.read(0, &header)
		return elfTable{
			at: uint64(header.Shoff), entry: uint64(header.Shentsize), count: uint64(header.Shnum),
			names: uint64(header.Shstrndx),
			section: func(at uint64) (elfSection, error) {
				var s elf.Section32
				failed := r.read(at, &s)
				return elfSection{
					name: s.Name, kind: elf.SectionType(s.Type), flags: uint64(s.Flags), at: uint64(s.Off),
					bytes: uint64(s.Size), link: s.Link,
				}, failed
			},
		}, err
	case elf.ELFCLASS64:
		var header elf.Header64
		err := r.read(0, &header)
		return elfTable{
			at: header.Shoff, entry: uint64(header.Shentsize), count: uint64(header.Shnum),
			names: uint64(header.Shstrndx),
			section: func(at uint64) (elfSection, error) {
				var s elf.Section64
				failed := r.read(at, &s)
				return elfSection{
					name: s.Name, kind: elf.SectionType(s.Type), flags: s.Flags, at: s.Off, bytes: s.Size, link: s.Link,
				}, failed
			},
		}, err
	case elf.ELFCLASSNONE:
	}
	return none, errNotProgram
}

const goSection = ".go.buildinfo\x00"

// sizeOf is the bytes of a fixed-size structure.
func sizeOf(v any) uint64 {
	return uint64(binary.Size(v)) //nolint:gosec // Only fixed-size structures, whose size is not negative.
}

func elfRegion(r programReader) (uint64, uint64, error) {
	table, err := elfSections(&r)
	if err != nil {
		return 0, 0, err
	}
	if table.count > maxSections || table.names >= table.count {
		return 0, 0, errNotProgram
	}
	names, err := table.section(table.at + table.names*table.entry)
	if err != nil {
		return 0, 0, err
	}
	if names.flags&uint64(elf.SHF_COMPRESSED) != 0 {
		return 0, 0, errCompressedNames
	}
	for i := range table.count {
		section, failed := table.section(table.at + i*table.entry)
		if failed != nil {
			return 0, 0, failed
		}
		var name [len(goSection)]byte
		// A name that runs past the file is not the one looked for.
		if r.read(names.at+uint64(section.name), &name) != nil || string(name[:]) != goSection {
			continue
		}
		if section.flags&uint64(elf.SHF_COMPRESSED) != 0 || section.kind == elf.SHT_NOBITS {
			return 0, 0, errNotProgram
		}
		return section.at, section.bytes, nil
	}
	return 0, 0, errNotProgram
}

func peRegion(r programReader) (uint64, uint64, error) {
	// The offset of the PE header is at a fixed place of the DOS header.
	const offsetAt, signature = 0x3c, "PE\x00\x00"
	var offset uint32
	var found [len(signature)]byte
	var header pe.FileHeader
	if err := r.read(offsetAt, &offset); err != nil {
		return 0, 0, err
	}
	if err := r.read(uint64(offset), &found); err != nil {
		return 0, 0, err
	}
	at := uint64(offset) + uint64(len(signature))
	if err := r.read(at, &header); err != nil {
		return 0, 0, err
	}
	if string(found[:]) != signature || header.NumberOfSections > maxSections {
		return 0, 0, errNotProgram
	}
	at += sizeOf(header) + uint64(header.SizeOfOptionalHeader)
	// As debug/buildinfo does: the data is the first section that is read, written and initialized.
	const data = pe.IMAGE_SCN_CNT_INITIALIZED_DATA | pe.IMAGE_SCN_MEM_READ | pe.IMAGE_SCN_MEM_WRITE
	const align32 = 0x600000
	for range header.NumberOfSections {
		var section pe.SectionHeader32
		if err := r.read(at, &section); err != nil {
			return 0, 0, err
		}
		if section.VirtualAddress != 0 && section.SizeOfRawData != 0 &&
			section.Characteristics&^uint32(align32) == data {
			return uint64(section.PointerToRawData), uint64(min(section.VirtualSize, section.SizeOfRawData)), nil
		}
		at += sizeOf(section)
	}
	return 0, 0, errNotProgram
}

func machoRegion(r programReader, wide bool) (uint64, uint64, error) {
	var header macho.FileHeader
	if err := r.read(0, &header); err != nil {
		return 0, 0, err
	}
	if header.Ncmd > maxLoadCommands {
		return 0, 0, errNotProgram
	}
	at := sizeOf(header)
	if wide {
		const reserved = 4
		at += reserved
	}
	sections := uint32(0)
	for range header.Ncmd {
		var command struct {
			Cmd macho.LoadCmd
			Len uint32
		}
		if err := r.read(at, &command); err != nil {
			return 0, 0, err
		}
		// A command holds at least its two words.
		if command.Len < commandHeader {
			return 0, 0, errNotProgram
		}
		if command.Cmd == macho.LoadCmdSegment || command.Cmd == macho.LoadCmdSegment64 {
			found, size, count, err := machoSegment(r, at, command.Cmd, maxSections-sections)
			if err != nil || size != 0 {
				return found, size, err
			}
			sections += count
		}
		at += uint64(command.Len)
	}
	return 0, 0, errNotProgram
}

// machoSegment looks for the section of build info among those of the segment at at, of which there may be no more
// than room. It gives the number of them.
func machoSegment(r programReader, at uint64, command macho.LoadCmd, room uint32) (uint64, uint64, uint32, error) {
	var count uint32
	var next func() (name [16]byte, offset uint32, size uint64, err error)
	if command == macho.LoadCmdSegment64 {
		var segment macho.Segment64
		if err := r.read(at, &segment); err != nil {
			return 0, 0, 0, err
		}
		count, at = segment.Nsect, at+sizeOf(segment)
		next = func() ([16]byte, uint32, uint64, error) {
			var s macho.Section64
			err := r.read(at, &s)
			at += sizeOf(s)
			return s.Name, s.Offset, s.Size, err
		}
	} else {
		var segment macho.Segment32
		if err := r.read(at, &segment); err != nil {
			return 0, 0, 0, err
		}
		count, at = segment.Nsect, at+sizeOf(segment)
		next = func() ([16]byte, uint32, uint64, error) {
			var s macho.Section32
			err := r.read(at, &s)
			at += sizeOf(s)
			return s.Name, s.Offset, uint64(s.Size), err
		}
	}
	if count > room {
		return 0, 0, 0, errNotProgram
	}
	want := [16]byte{}
	copy(want[:], "__go_buildinfo")
	for range count {
		name, offset, size, err := next()
		if err != nil {
			return 0, 0, 0, err
		}
		if name == want {
			return uint64(offset), size, count, nil
		}
	}
	return 0, 0, count, nil
}

const (
	infoMagic = "\xff Go buildinf:"
	// The header of a build info, which starts at a multiple of infoAlign from the start of its region.
	infoHeader = 32
	infoAlign  = 16
)

// findInfo is the offset in the file of the build info in the region, which it reads in pieces.
func findInfo(file io.ReaderAt, at, size uint64) (int64, error) {
	buffer := make([]byte, scanBytes)
	// The region is inside the file, so its bounds are file offsets.
	first, length := int64(at), int64(size) //nolint:gosec // Bounded by the size of the file.
	region := io.NewSectionReader(file, first, length)
	for start := first; ; {
		n, err := io.ReadFull(region, buffer)
		for i := 0; i+len(infoMagic) <= n; i += infoAlign {
			if string(buffer[i:i+len(infoMagic)]) == infoMagic {
				return start + int64(i), nil
			}
		}
		if err != nil {
			return 0, errNotProgram
		}
		start += int64(n)
	}
}

// parseInfo reads the build info that starts the reader: its header and the two strings that follow it.
func parseInfo(r io.Reader) (*debug.BuildInfo, error) {
	var header [infoHeader]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, errNotProgram
	}
	const flagsAt, inline = 15, 0x2
	if header[flagsAt]&inline == 0 {
		return nil, errNotProgram
	}
	version, err := readText(r, maxVersionBytes)
	if err != nil {
		return nil, err
	}
	module, err := readText(r, maxModuleBytes)
	if err != nil {
		return nil, err
	}
	// The module lines are between two marks of 16 bytes.
	const mark = 16
	if len(module) > 2*mark && module[len(module)-mark-1] == '\n' {
		module = module[mark : len(module)-mark]
	} else {
		module = nil
	}
	info, err := debug.ParseBuildInfo(string(module))
	if err != nil || len(version) == 0 {
		return nil, errNotProgram
	}
	info.GoVersion = string(bytes.TrimSpace(version))
	return info, nil
}

// readText reads a string that its length, a varint, precedes.
func readText(r io.Reader, limit int) ([]byte, error) {
	length, err := binary.ReadUvarint(byteReader{r})
	if err != nil || length > uint64(limit) { //nolint:gosec // A limit is a positive constant.
		return nil, errNotProgram
	}
	text := make([]byte, length)
	if _, err = io.ReadFull(r, text); err != nil {
		return nil, errNotProgram
	}
	return text, nil
}

type byteReader struct{ io.Reader }

// ReadByte implements io.ByteReader.
func (r byteReader) ReadByte() (byte, error) {
	var b [1]byte
	_, err := io.ReadFull(r.Reader, b[:])
	return b[0], err
}
