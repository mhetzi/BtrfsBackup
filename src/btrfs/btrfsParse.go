package btrfs

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"unicode/utf8"
)

const (
	streamMagic   = "btrfs-stream\x00"
	streamVersion = 1
	maxCommandLen = 64 << 20
)

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

func btrfsCRC32C(data []byte) uint32 {
	return ^crc32.Update(^uint32(0), crc32cTable, data)
}

// CommandType is the command identifier used by the btrfs send stream format.
type CommandType uint16

const (
	CmdUnspec CommandType = iota
	CmdSubvol
	CmdSnapshot
	CmdMkfile
	CmdMkdir
	CmdMknod
	CmdMkfifo
	CmdMksock
	CmdSymlink
	CmdRename
	CmdLink
	CmdUnlink
	CmdRmdir
	CmdSetXattr
	CmdRemoveXattr
	CmdWrite
	CmdClone
	CmdTruncate
	CmdChmod
	CmdChown
	CmdUtimes
	CmdEnd
	CmdUpdateExtent
)

// AttributeType is the type identifier of a command TLV.
type AttributeType uint16

const (
	AttrUnspec AttributeType = iota
	AttrUUID
	AttrCtransid
	AttrIno
	AttrSize
	AttrMode
	AttrUID
	AttrGID
	AttrRdev
	AttrCtime
	AttrMtime
	AttrAtime
	AttrOtime
	AttrXattrName
	AttrXattrData
	AttrPath
	AttrPathTo
	AttrPathLink
	AttrFileOffset
	AttrData
	AttrCloneUUID
	AttrCloneCtransid
	AttrClonePath
	AttrCloneOffset
	AttrCloneLen
)

type CommandHeader struct {
	Length uint32
	Type   CommandType
	CRC32C uint32
}

type Attribute struct {
	Type  AttributeType
	Value []byte
}

// Command contains one complete btrfs send command. Attributes retain stream order.
type Command struct {
	Header     CommandHeader
	Attributes []Attribute
}

type BtrfsReader struct {
	r       *bufio.Reader
	version uint32
}

func NewBtrfsReader(r io.Reader) (*BtrfsReader, error) {
	br := &BtrfsReader{r: bufio.NewReader(r)}
	magic := make([]byte, len(streamMagic))
	if _, err := io.ReadFull(br.r, magic); err != nil {
		return nil, fmt.Errorf("read btrfs stream header: %w", err)
	}
	if string(magic) != streamMagic {
		return nil, errors.New("invalid btrfs stream magic")
	}
	if err := binary.Read(br.r, binary.LittleEndian, &br.version); err != nil {
		return nil, fmt.Errorf("read btrfs stream version: %w", err)
	}
	if br.version != streamVersion {
		return nil, fmt.Errorf("unsupported btrfs stream version %d", br.version)
	}
	return br, nil
}

func (r *BtrfsReader) Version() uint32 { return r.version }

// Next reads the next command. It returns io.EOF after the stream's final byte.
func (r *BtrfsReader) Next() (*Command, error) {
	var headerBytes [10]byte
	if _, err := io.ReadFull(r.r, headerBytes[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("read command header: %w", err)
	}
	header := CommandHeader{
		Length: binary.LittleEndian.Uint32(headerBytes[0:4]),
		Type:   CommandType(binary.LittleEndian.Uint16(headerBytes[4:6])),
		CRC32C: binary.LittleEndian.Uint32(headerBytes[6:10]),
	}
	if header.Length > maxCommandLen {
		return nil, fmt.Errorf("command payload is too large: %d bytes", header.Length)
	}
	payload := make([]byte, header.Length)
	if _, err := io.ReadFull(r.r, payload); err != nil {
		return nil, fmt.Errorf("read command payload: %w", err)
	}
	check := make([]byte, 10+len(payload))
	copy(check, headerBytes[:])
	for i := 6; i < 10; i++ {
		check[i] = 0
	}
	copy(check[10:], payload)
	if got := btrfsCRC32C(check); got != header.CRC32C {
		return nil, fmt.Errorf("command CRC32C mismatch: got %08x, want %08x", got, header.CRC32C)
	}
	attributes, err := parseAttributes(payload)
	if err != nil {
		return nil, err
	}
	return &Command{Header: header, Attributes: attributes}, nil
}

func parseAttributes(payload []byte) ([]Attribute, error) {
	var attributes []Attribute
	for len(payload) > 0 {
		if len(payload) < 4 {
			return nil, errors.New("truncated btrfs attribute header")
		}
		kind := AttributeType(binary.LittleEndian.Uint16(payload[0:2]))
		length := int(binary.LittleEndian.Uint16(payload[2:4]))
		payload = payload[4:]
		if length > len(payload) {
			return nil, fmt.Errorf("truncated btrfs attribute %d", kind)
		}
		value := append([]byte(nil), payload[:length]...)
		attributes = append(attributes, Attribute{Type: kind, Value: value})
		payload = payload[length:]
	}
	return attributes, nil
}

func (c *Command) Attribute(kind AttributeType) ([]byte, bool) {
	for _, attribute := range c.Attributes {
		if attribute.Type == kind {
			return attribute.Value, true
		}
	}
	return nil, false
}

func (c *Command) Uint64(kind AttributeType) (uint64, error) {
	value, ok := c.Attribute(kind)
	if !ok {
		return 0, fmt.Errorf("attribute %d is missing", kind)
	}
	if len(value) != 8 {
		return 0, fmt.Errorf("attribute %d has length %d, want 8", kind, len(value))
	}
	return binary.LittleEndian.Uint64(value), nil
}

func (c *Command) String(kind AttributeType) (string, error) {
	value, ok := c.Attribute(kind)
	if !ok {
		return "", fmt.Errorf("attribute %d is missing", kind)
	}
	if len(value) > 0 && value[len(value)-1] == 0 {
		value = value[:len(value)-1]
	}
	if !utf8.Valid(value) {
		return "", fmt.Errorf("attribute %d is not valid UTF-8", kind)
	}
	return string(value), nil
}

func (c *Command) Bytes(kind AttributeType) ([]byte, error) {
	value, ok := c.Attribute(kind)
	if !ok {
		return nil, fmt.Errorf("attribute %d is missing", kind)
	}
	return append([]byte(nil), value...), nil
}
