package guestagent

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHandleDownloadFileFramesData(t *testing.T) {
	tests := []struct {
		name           string
		data           []byte
		wantDataFrames int
	}{
		{name: "empty file", data: nil, wantDataFrames: 0},
		{name: "small file", data: []byte("hello guest"), wantDataFrames: 1},
		{
			name:           "file larger than one frame",
			data:           bytes.Repeat([]byte("x"), downloadFileFrameSize+1),
			wantDataFrames: 2,
		},
		{
			name:           "multiple data frames",
			data:           bytes.Repeat([]byte("y"), 2*downloadFileFrameSize+17),
			wantDataFrames: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire := serveDownloadFile(t, tt.data)
			assertDownloadFrames(t, wire, tt.data)
			if got := len(decodeDownloadFrames(t, wire)) - 1; got != tt.wantDataFrames {
				t.Fatalf("data frame count = %d, want %d", got, tt.wantDataFrames)
			}
		})
	}
}

func TestHandleDownloadFileAdversarialBinaryFrames(t *testing.T) {
	marker := []byte(`{"kind":"download_complete"}`)
	beginning := bytes.Repeat([]byte{' '}, downloadFileFrameSize)
	copy(beginning, marker)

	middle := bytes.Repeat([]byte{0xa5}, downloadFileFrameSize)
	copy(middle[downloadFileFrameSize/2:], marker)

	end := bytes.Repeat([]byte{0x5a}, downloadFileFrameSize)
	copy(end[len(end)-len(marker):], marker)

	repeatedAcrossBoundary := append(
		bytes.Repeat([]byte{0}, downloadFileFrameSize-len(marker)/2),
		bytes.Repeat(marker, 2*downloadFileFrameSize/len(marker)+4)...,
	)

	randomData := make([]byte, 2*downloadFileFrameSize+101)
	randomSource := rand.New(rand.NewSource(20261210))
	if _, err := randomSource.Read(randomData); err != nil {
		t.Fatalf("generate deterministic random data: %v", err)
	}
	randomData[0] = 0xff
	for _, offset := range []int{downloadFileFrameSize - 7, downloadFileFrameSize + 19, len(randomData) - len(marker)} {
		copy(randomData[offset:], marker)
	}

	tests := []struct {
		name                string
		data                []byte
		inputMatchesControl bool
	}{
		{name: "empty", data: nil},
		{name: "one byte", data: []byte{'{'}},
		{name: "exact completion JSON", data: marker, inputMatchesControl: true},
		{name: "concatenated completion JSON", data: bytes.Repeat(marker, 3)},
		{name: "completion JSON at chunk beginning", data: beginning, inputMatchesControl: true},
		{name: "completion JSON at chunk middle", data: middle},
		{name: "completion JSON at chunk end", data: end},
		{name: "repeated markers across chunk boundary", data: repeatedAcrossBoundary},
		{name: "deterministic random binary with markers", data: randomData},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hostDownloadCompletePredicate(tt.data); got != tt.inputMatchesControl {
				t.Fatalf("input host predicate = %t, want %t", got, tt.inputMatchesControl)
			}
			if got := isDownloadCompleteFrame(tt.data); got != tt.inputMatchesControl {
				t.Fatalf("guest predicate = %t, want host predicate %t", got, tt.inputMatchesControl)
			}

			wire := serveDownloadFile(t, tt.data)
			assertDownloadFrames(t, wire, tt.data)

			frames := decodeDownloadFrames(t, wire)
			for i, frame := range frames[:len(frames)-1] {
				if len(frame) == 0 || len(frame) > downloadFileFrameSize {
					t.Fatalf("data frame %d length = %d, want 1..%d", i, len(frame), downloadFileFrameSize)
				}
				if hostDownloadCompletePredicate(frame) {
					t.Fatalf("data frame %d matches the host completion predicate", i)
				}
				if got := isDownloadCompleteFrame(frame); got != hostDownloadCompletePredicate(frame) {
					t.Fatalf("data frame %d guest predicate = %t, differs from host predicate", i, got)
				}
			}
		})
	}
}

func TestWriteDownloadDataFramesPropagatesPartialWritesAndFailures(t *testing.T) {
	sentinel := errors.New("injected write failure")
	tests := []struct {
		name      string
		writer    *downloadTestConn
		wantError error
	}{
		{
			name: "partial write",
			writer: &downloadTestConn{
				failAt:    1,
				failErr:   io.ErrShortWrite,
				partialAt: true,
			},
			wantError: io.ErrShortWrite,
		},
		{
			name: "write failure",
			writer: &downloadTestConn{
				failAt:  1,
				failErr: sentinel,
			},
			wantError: sentinel,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := writeDownloadDataFrames(tt.writer, []byte("payload"))
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("writeDownloadDataFrames() error = %v, want %v", err, tt.wantError)
			}
		})
	}
}

func TestHandleDownloadFileDoesNotCompleteAfterDataWriteFailure(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("z"), downloadFileFrameSize+1)
	if err := os.WriteFile(filepath.Join(dir, "file.bin"), data, 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	conn := &downloadTestConn{
		failAt:  3, // First frame header/body succeed; the next frame header fails.
		failErr: errors.New("injected second-frame failure"),
	}
	server := &Server{limits: DefaultWorkspaceLimits()}
	server.handleDownloadFile(conn, downloadRequest(dir, "file.bin"))

	if conn.writeCalls != 3 {
		t.Fatalf("write calls = %d, want 3 and no completion writes", conn.writeCalls)
	}
	frames := decodeDownloadFrames(t, conn.wire.Bytes())
	if len(frames) != 1 || len(frames[0]) != downloadFileFrameSize {
		t.Fatalf("frames written before failure = %d, want one complete data frame", len(frames))
	}
	if hostDownloadCompletePredicate(frames[0]) {
		t.Fatal("data frame unexpectedly matched the completion predicate")
	}
}

func TestHandleDownloadFileReadErrorKeepsErrorResponse(t *testing.T) {
	dir := t.TempDir()
	conn := &downloadTestConn{}
	server := &Server{limits: DefaultWorkspaceLimits()}
	server.handleDownloadFile(conn, downloadRequest(dir, "missing.txt"))

	frames := decodeDownloadFrames(t, conn.wire.Bytes())
	if len(frames) != 1 {
		t.Fatalf("frame count = %d, want one error response", len(frames))
	}
	var response map[string]any
	if err := json.Unmarshal(frames[0], &response); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if response["kind"] != "error" {
		t.Fatalf("response kind = %v, want error", response["kind"])
	}
	if response["code"] != float64(404) {
		t.Fatalf("response code = %v, want 404", response["code"])
	}
}

func serveDownloadFile(t *testing.T, data []byte) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file.bin"), data, 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	conn := &downloadTestConn{}
	server := &Server{limits: DefaultWorkspaceLimits()}
	server.handleDownloadFile(conn, downloadRequest(dir, "file.bin"))
	return bytes.Clone(conn.wire.Bytes())
}

func downloadRequest(workspaceDir, path string) map[string]any {
	return map[string]any{
		"project_id":    "project-1",
		"path":          path,
		"workspace_dir": workspaceDir,
	}
}

func assertDownloadFrames(t *testing.T, wire, want []byte) {
	t.Helper()
	frames := decodeDownloadFrames(t, wire)
	if len(frames) == 0 {
		t.Fatal("download emitted no frames")
	}

	completionCount := 0
	for i, frame := range frames {
		if len(frame) == 0 || len(frame) > downloadFileFrameSize {
			t.Fatalf("frame %d length = %d, want 1..%d", i, len(frame), downloadFileFrameSize)
		}
		if hostDownloadCompletePredicate(frame) {
			completionCount++
			if i != len(frames)-1 {
				t.Fatalf("completion control frame at index %d precedes later frames", i)
			}
		}
	}
	if completionCount != 1 {
		t.Fatalf("completion control frame count = %d, want exactly 1", completionCount)
	}

	completion := frames[len(frames)-1]
	if !hostDownloadCompletePredicate(completion) {
		t.Fatal("last frame is not download_complete")
	}
	var response map[string]any
	if err := json.Unmarshal(completion, &response); err != nil {
		t.Fatalf("decode completion frame: %v", err)
	}
	if response["project_id"] != "project-1" || response["path"] != "file.bin" || response["status"] != "ok" {
		t.Fatalf("unexpected completion response: %#v", response)
	}

	var data bytes.Buffer
	for _, frame := range frames[:len(frames)-1] {
		if len(frame) == 0 || len(frame) > downloadFileFrameSize {
			t.Fatalf("data frame length = %d, want 1..%d", len(frame), downloadFileFrameSize)
		}
		if hostDownloadCompletePredicate(frame) {
			t.Fatal("binary data frame matches the host completion predicate")
		}
		data.Write(frame)
	}
	if !bytes.Equal(data.Bytes(), want) {
		t.Fatalf("reconstructed file differs: got %d bytes, want %d", data.Len(), len(want))
	}
}

func hostDownloadCompletePredicate(payload []byte) bool {
	if len(payload) == 0 || payload[0] != '{' {
		return false
	}
	var msg map[string]any
	if err := json.Unmarshal(payload, &msg); err != nil {
		return false
	}
	kind, _ := msg["kind"].(string)
	return kind == "download_complete"
}

func decodeDownloadFrames(t *testing.T, wire []byte) [][]byte {
	t.Helper()
	reader := bytes.NewReader(wire)
	var frames [][]byte
	for reader.Len() > 0 {
		var lengthBytes [4]byte
		if _, err := io.ReadFull(reader, lengthBytes[:]); err != nil {
			t.Fatalf("read frame length: %v", err)
		}
		length := binary.BigEndian.Uint32(lengthBytes[:])
		if length == 0 || length > maxVsockFrameSize {
			t.Fatalf("invalid encoded frame length: %d", length)
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(reader, payload); err != nil {
			t.Fatalf("read frame payload: %v", err)
		}
		frames = append(frames, payload)
	}
	return frames
}

type downloadTestConn struct {
	wire       bytes.Buffer
	writeCalls int
	failAt     int
	failErr    error
	partialAt  bool
}

func (c *downloadTestConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *downloadTestConn) Close() error                     { return nil }
func (c *downloadTestConn) LocalAddr() net.Addr              { return downloadTestAddr("local") }
func (c *downloadTestConn) RemoteAddr() net.Addr             { return downloadTestAddr("remote") }
func (c *downloadTestConn) SetDeadline(time.Time) error      { return nil }
func (c *downloadTestConn) SetReadDeadline(time.Time) error  { return nil }
func (c *downloadTestConn) SetWriteDeadline(time.Time) error { return nil }

func (c *downloadTestConn) Write(p []byte) (int, error) {
	c.writeCalls++
	if c.failAt == c.writeCalls {
		if c.partialAt {
			n := len(p) / 2
			_, _ = c.wire.Write(p[:n])
			return n, c.failErr
		}
		return 0, c.failErr
	}
	return c.wire.Write(p)
}

type downloadTestAddr string

func (a downloadTestAddr) Network() string { return string(a) }
func (a downloadTestAddr) String() string  { return string(a) }
