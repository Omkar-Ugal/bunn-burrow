// Package protocol defines the streaming IPC protocol used for communication
// between the bunn CLI and the bunn-burrowd daemon over a Unix domain socket.
//
// Frame format:
//
//	+----------------+----------------+----------------+----------------+
//	|     Length     |    Flags       |   StreamID     |   SeqNum       |
//	+----------------+----------------+----------------+----------------+
//	|                         Payload (Length bytes)                         |
//	+------------------------------------------------------------------------+
//
// Fields:
//
//	Length   (4 bytes, big-endian uint32): Payload size in bytes (max 1 MiB).
//	Flags    (2 bytes, big-endian uint16): Bitmask of frame flags.
//	StreamID (4 bytes, big-endian uint32): Logical stream identifier; 0 =
//	  control plane / connection-level.
//	SeqNum   (4 bytes, big-endian uint32): Per-stream sequence number for
//	  ordering and duplicate detection.
//	Payload  (Length bytes): Message content (JSON or raw bytes).
//
// Frame flags:
//
//	KindEndStream (0x01): Final frame of a stream (no more data).
//	KindControl   (0x02): Control-plane message (JSON payload).
//	KindBinary    (0x04): Payload is raw bytes, not JSON.
//	KindCompressed(0x08): Payload is compressed (future).
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Frame header size in bytes: 4 (length) + 2 (flags) + 4 (stream ID) + 4 (seq).
const frameHeaderSize = 14

// MaxFrameSize is the maximum payload size for a single frame (1 MiB).
const MaxFrameSize = 1 << 20

// Frame flags.
const (
	// KindEndStream indicates the final frame of a stream (no more data).
	KindEndStream uint16 = 0x01
	// KindControl indicates a control-plane message (JSON payload).
	KindControl uint16 = 0x02
	// KindBinary indicates the payload is raw bytes, not JSON.
	KindBinary uint16 = 0x04
	// KindCompressed indicates the payload is compressed (future use).
	KindCompressed uint16 = 0x08
)

// Frame represents a single frame on the wire.
type Frame struct {
	// Length is the payload size in bytes.
	Length uint32
	// Flags is a bitmask of frame flags.
	Flags uint16
	// StreamID identifies the logical stream; 0 is control plane.
	StreamID uint32
	// SeqNum is the per-stream sequence number.
	SeqNum uint32
	// Payload holds the frame data.
	Payload []byte
}

// EncodeFrame serializes a Frame into its wire representation.
func EncodeFrame(f *Frame) ([]byte, error) {
	if f.Length > MaxFrameSize {
		return nil, errors.New("frame length exceeds maximum")
	}
	if uint32(len(f.Payload)) != f.Length {
		return nil, errors.New("payload length does not match Frame.Length")
	}

	buf := make([]byte, frameHeaderSize+f.Length)

	// Length (4 bytes, big-endian).
	binary.BigEndian.PutUint32(buf[0:4], f.Length)
	// Flags (2 bytes, big-endian).
	binary.BigEndian.PutUint16(buf[4:6], f.Flags)
	// StreamID (4 bytes, big-endian).
	binary.BigEndian.PutUint32(buf[6:10], f.StreamID)
	// SeqNum (4 bytes, big-endian).
	binary.BigEndian.PutUint32(buf[10:14], f.SeqNum)

	// Payload.
	copy(buf[frameHeaderSize:], f.Payload)

	return buf, nil
}

// DecodeFrame reads a single frame from the reader.
// It returns io.EOF if the connection is closed cleanly.
func DecodeFrame(r io.Reader) (*Frame, error) {
	var header [frameHeaderSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("read frame header: %w", err)
	}

	length := binary.BigEndian.Uint32(header[0:4])
	if length > MaxFrameSize {
		return nil, fmt.Errorf("frame length %d exceeds maximum %d", length, MaxFrameSize)
	}

	flags := binary.BigEndian.Uint16(header[4:6])
	streamID := binary.BigEndian.Uint32(header[6:10])
	seqNum := binary.BigEndian.Uint32(header[10:14])

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return nil, fmt.Errorf("read frame payload: %w", err)
		}
	}

	return &Frame{
		Length:   length,
		Flags:    flags,
		StreamID: streamID,
		SeqNum:   seqNum,
		Payload:  payload,
	}, nil
}

// WriteFrame writes a single frame to the writer.
func WriteFrame(w io.Writer, f *Frame) error {
	buf, err := EncodeFrame(f)
	if err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}

// IsControl reports whether the frame is a control-plane message.
func (f *Frame) IsControl() bool {
	return f.Flags&KindControl != 0
}

// IsEndStream reports whether the frame is the final frame of a stream.
func (f *Frame) IsEndStream() bool {
	return f.Flags&KindEndStream != 0
}

// IsBinary reports whether the frame payload is raw bytes (not JSON).
func (f *Frame) IsBinary() bool {
	return f.Flags&KindBinary != 0
}

// IsCompressed reports whether the frame payload is compressed.
func (f *Frame) IsCompressed() bool {
	return f.Flags&KindCompressed != 0
}

var _ = binary.BigEndian.Uint32
