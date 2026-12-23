package pack

import (
	"debug/buildinfo"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"runtime/debug"
)

var (
	errNotProgram      = errors.New("pack: the file is not a program whose build info is read")
	errCompressedNames = errors.New("pack: the program's table of section names is compressed")
)

// guardedBuildInfo is buildinfo.ReadFile for a binary that anyone may have made. The reader of ELF inflates a
// compressed table of section names to whatever size the file claims, so such a file is not given to it, and neither is
// one that is not an ELF, PE or Mach-O program of one architecture.
func guardedBuildInfo(path string) (*debug.BuildInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err = errors.Join(checkProgram(file), file.Close()); err != nil {
		return nil, err
	}
	return buildinfo.ReadFile(path)
}

func checkProgram(file io.ReaderAt) error {
	var magic [4]byte
	if _, err := file.ReadAt(magic[:], 0); err != nil {
		return errNotProgram
	}
	if string(magic[:]) == elf.ELFMAG {
		return checkELF(file)
	}
	if string(magic[:2]) == "MZ" {
		return nil
	}
	// Mach-O, of 32 and 64 bits, in either byte order.
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		if number := order.Uint32(magic[:]); number == macho.Magic32 || number == macho.Magic64 {
			return nil
		}
	}
	return errNotProgram
}

// elfReader reads the structures of an ELF file.
type elfReader struct {
	file  io.ReaderAt
	order binary.ByteOrder
}

func (r elfReader) read(at uint64, into any) error {
	if at > math.MaxInt64 {
		return errNotProgram
	}
	if binary.Read(io.NewSectionReader(r.file, int64(at), int64(binary.Size(into))), r.order, into) != nil {
		return errNotProgram
	}
	return nil
}

// elfSection is what of a section header the check reads.
type elfSection struct {
	flags uint64
	link  uint32
}

// checkELF refuses an ELF file whose table of section names is compressed.
func checkELF(file io.ReaderAt) error {
	var ident [elf.EI_NIDENT]byte
	if _, err := file.ReadAt(ident[:], 0); err != nil {
		return errNotProgram
	}
	r := elfReader{file: file, order: binary.LittleEndian}
	if elf.Data(ident[elf.EI_DATA]) == elf.ELFDATA2MSB {
		r.order = binary.BigEndian
	}
	var table, size, index uint64
	var section func(at uint64) (elfSection, error)
	switch elf.Class(ident[elf.EI_CLASS]) {
	case elf.ELFCLASS32:
		var header elf.Header32
		if err := r.read(0, &header); err != nil {
			return err
		}
		table, size, index = uint64(header.Shoff), uint64(header.Shentsize), uint64(header.Shstrndx)
		section = func(at uint64) (elfSection, error) {
			var s elf.Section32
			err := r.read(at, &s)
			return elfSection{flags: uint64(s.Flags), link: s.Link}, err
		}
	case elf.ELFCLASS64:
		var header elf.Header64
		if err := r.read(0, &header); err != nil {
			return err
		}
		table, size, index = header.Shoff, uint64(header.Shentsize), uint64(header.Shstrndx)
		section = func(at uint64) (elfSection, error) {
			var s elf.Section64
			err := r.read(at, &s)
			return elfSection{flags: s.Flags, link: s.Link}, err
		}
	case elf.ELFCLASSNONE:
		return errNotProgram
	default:
		return errNotProgram
	}
	if table == 0 {
		return nil
	}
	// A large table names the section of names in its first section.
	if index == uint64(elf.SHN_XINDEX) {
		first, err := section(table)
		if err != nil {
			return err
		}
		index = uint64(first.link)
	}
	names, err := section(table + index*size)
	if err != nil {
		return err
	}
	if names.flags&uint64(elf.SHF_COMPRESSED) != 0 {
		return errCompressedNames
	}
	return nil
}
