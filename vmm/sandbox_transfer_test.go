package vmm

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestWriteVsockFrameUsesBigEndianLength(t *testing.T) {
	var wire bytes.Buffer
	payload := []byte("abc")

	if err := writeVsockFrame(&wire, payload); err != nil {
		t.Fatalf("writeVsockFrame() error = %v", err)
	}
	if got := binary.BigEndian.Uint32(wire.Bytes()[:4]); got != uint32(len(payload)) {
		t.Fatalf("frame length = %d, want %d", got, len(payload))
	}
	if got := wire.Bytes()[4:]; !bytes.Equal(got, payload) {
		t.Fatalf("frame payload = %q, want %q", got, payload)
	}
}

func TestReadVsockFrameHandlesPartialReads(t *testing.T) {
	payload := []byte("fragmented frame")
	var wire bytes.Buffer
	if err := writeVsockFrame(&wire, payload); err != nil {
		t.Fatalf("writeVsockFrame() error = %v", err)
	}

	got, err := readVsockFrame(&chunkReader{reader: bytes.NewReader(wire.Bytes()), max: 1})
	if err != nil {
		t.Fatalf("readVsockFrame() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload = %q, want %q", got, payload)
	}
}

func TestReadVsockFrameRejectsInvalidAndTruncatedFrames(t *testing.T) {
	tests := []struct {
		name string
		wire []byte
	}{
		{
			name: "zero length",
			wire: []byte{0, 0, 0, 0},
		},
		{
			name: "over limit",
			wire: []byte{0, 0x10, 0, 1},
		},
		{
			name: "truncated header",
			wire: []byte{0, 0},
		},
		{
			name: "truncated payload",
			wire: []byte{0, 0, 0, 3, 'a'},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := readVsockFrame(bytes.NewReader(tt.wire))
			if err == nil {
				t.Fatal("readVsockFrame() succeeded, want error")
			}
		})
	}
}

func TestWriteVsockFramePropagatesPartialWriteError(t *testing.T) {
	err := writeVsockFrame(shortErrorWriter{}, []byte("payload"))
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("writeVsockFrame() error = %v, want %v", err, io.ErrShortWrite)
	}
}

func TestWriteUploadDataFramesAvoidsCompletionMarker(t *testing.T) {
	marker := []byte(`{"kind":"upload_complete"}`)
	payload := bytes.Repeat([]byte{' '}, uploadDataFrameSize)
	copy(payload, marker)

	var wire bytes.Buffer
	if err := writeUploadDataFrames(&wire, payload); err != nil {
		t.Fatalf("writeUploadDataFrames() error = %v", err)
	}

	reader := bytes.NewReader(wire.Bytes())
	var reconstructed []byte
	frameCount := 0
	for reader.Len() > 0 {
		frame, err := readVsockFrame(reader)
		if err != nil {
			t.Fatalf("readVsockFrame() error = %v", err)
		}
		if isUploadCompleteFrame(frame) {
			t.Fatal("binary data frame matches upload_complete predicate")
		}
		if len(frame) > maxGuestAgentFrameSize {
			t.Fatalf("frame length = %d, exceeds limit", len(frame))
		}
		reconstructed = append(reconstructed, frame...)
		frameCount++
	}

	if frameCount < 2 {
		t.Fatalf("frame count = %d, want split collision frames", frameCount)
	}
	if !bytes.Equal(reconstructed, payload) {
		t.Fatal("split frames did not reconstruct the original byte sequence")
	}
}

func TestUploadProjectOverConnTransfersArchives(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
	}{
		{name: "empty file", content: []byte{}},
		{name: "small file", content: []byte("hello guest")},
		{name: "multiple frames", content: bytes.Repeat([]byte("x"), uploadDataFrameSize+17)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := &Project{ID: "project-1", Files: map[string][]byte{"file.txt": tt.content}}
			if err := validateProject(project); err != nil {
				t.Fatalf("validateProject() error = %v", err)
			}
			archive, err := projectToTar(project)
			if err != nil {
				t.Fatalf("projectToTar() error = %v", err)
			}

			received := runSuccessfulUpload(t, project.ID, archive)
			if !bytes.Equal(received, archive) {
				t.Fatal("guest received different archive bytes")
			}
			assertSingleTarFile(t, received, "file.txt", tt.content)
		})
	}
}

func TestUploadProjectOverConnAvoidsTarMarkerCollision(t *testing.T) {
	const fileSize = 600_000
	content := bytes.Repeat([]byte{'x'}, fileSize)
	collisionOffset := uploadDataFrameSize - 512
	collisionFrame := bytes.Repeat([]byte{' '}, uploadDataFrameSize)
	copy(collisionFrame, []byte(`{"kind":"upload_complete"}`))
	copy(content[collisionOffset:collisionOffset+uploadDataFrameSize], collisionFrame)

	project := &Project{ID: "collision-project", Files: map[string][]byte{"file.txt": content}}
	if err := validateProject(project); err != nil {
		t.Fatalf("validateProject() error = %v", err)
	}
	archive, err := projectToTar(project)
	if err != nil {
		t.Fatalf("projectToTar() error = %v", err)
	}
	if !isUploadCompleteFrame(archive[uploadDataFrameSize : 2*uploadDataFrameSize]) {
		t.Fatal("test archive does not contain the intended colliding frame")
	}

	received := runSuccessfulUpload(t, project.ID, archive)
	if !bytes.Equal(received, archive) {
		t.Fatal("collision splitting changed the archive byte sequence")
	}
	assertSingleTarFile(t, received, "file.txt", content)
}

func TestUploadProjectOverConnValidatesStartAcknowledgement(t *testing.T) {
	tests := []struct {
		name        string
		writeReply  func(net.Conn) error
		wantErrText string
	}{
		{
			name: "wrong acknowledgement order",
			writeReply: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_finished", "project_id": "project-1", "status": "ok",
				})
			},
			wantErrText: "expected \"upload_started\"",
		},
		{
			name: "wrong project id",
			writeReply: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_started", "project_id": "other-project",
				})
			},
			wantErrText: "project_id mismatch",
		},
		{
			name: "guest error",
			writeReply: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "error", "message": "upload rejected",
				})
			},
			wantErrText: "upload rejected",
		},
		{
			name: "malformed JSON",
			writeReply: func(conn net.Conn) error {
				return writeVsockFrame(conn, []byte("{"))
			},
			wantErrText: "decode guest JSON frame",
		},
		{
			name: "zero frame length",
			writeReply: func(conn net.Conn) error {
				return writeRawFrameLength(conn, 0)
			},
			wantErrText: "invalid vsock frame length",
		},
		{
			name: "frame over limit",
			writeReply: func(conn net.Conn) error {
				return writeRawFrameLength(conn, maxGuestAgentFrameSize+1)
			},
			wantErrText: "invalid vsock frame length",
		},
		{
			name: "truncated frame header",
			writeReply: func(conn net.Conn) error {
				return writeFull(conn, []byte{0, 0})
			},
			wantErrText: "closed before upload_started",
		},
		{
			name: "truncated frame payload",
			writeReply: func(conn net.Conn) error {
				if err := writeRawFrameLength(conn, 5); err != nil {
					return err
				}
				return writeFull(conn, []byte{'{'})
			},
			wantErrText: "closed before upload_started",
		},
		{
			name: "missing start acknowledgement",
			writeReply: func(net.Conn) error {
				return nil
			},
			wantErrText: "closed before upload_started",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runUploadAttempt(t, func(conn net.Conn) error {
				if _, err := readVsockJSONFrame(conn); err != nil {
					return err
				}
				return tt.writeReply(conn)
			})
			if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
				t.Fatalf("uploadProjectOverConn() error = %v, want substring %q", err, tt.wantErrText)
			}
		})
	}
}

func TestUploadProjectOverConnValidatesFinishedAcknowledgement(t *testing.T) {
	tests := []struct {
		name        string
		writeFinal  func(net.Conn) error
		wantErrText string
	}{
		{
			name: "wrong acknowledgement order",
			writeFinal: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_started", "project_id": "project-1",
				})
			},
			wantErrText: "expected \"upload_finished\"",
		},
		{
			name: "wrong project id",
			writeFinal: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_finished", "project_id": "other-project", "status": "ok",
				})
			},
			wantErrText: "project_id mismatch",
		},
		{
			name: "wrong status",
			writeFinal: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_finished", "project_id": "project-1", "status": "failed",
				})
			},
			wantErrText: "unexpected status",
		},
		{
			name: "guest error",
			writeFinal: func(conn net.Conn) error {
				return writeVsockJSONFrame(conn, map[string]any{
					"kind": "error", "message": "extraction failed",
				})
			},
			wantErrText: "extraction failed",
		},
		{
			name: "malformed JSON",
			writeFinal: func(conn net.Conn) error {
				return writeVsockFrame(conn, []byte("{"))
			},
			wantErrText: "decode guest JSON frame",
		},
		{
			name: "invalid length",
			writeFinal: func(conn net.Conn) error {
				return writeRawFrameLength(conn, 0)
			},
			wantErrText: "invalid vsock frame length",
		},
		{
			name: "truncated payload",
			writeFinal: func(conn net.Conn) error {
				if err := writeRawFrameLength(conn, 5); err != nil {
					return err
				}
				return writeFull(conn, []byte{'{'})
			},
			wantErrText: "closed before upload_finished",
		},
		{
			name: "missing final acknowledgement",
			writeFinal: func(net.Conn) error {
				return nil
			},
			wantErrText: "closed before upload_finished",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := runUploadAttempt(t, func(conn net.Conn) error {
				if _, err := readVsockJSONFrame(conn); err != nil {
					return err
				}
				if err := writeVsockJSONFrame(conn, map[string]any{
					"kind": "upload_started", "project_id": "project-1", "status": "ready",
				}); err != nil {
					return err
				}
				if err := readUploadUntilComplete(conn); err != nil {
					return err
				}
				return tt.writeFinal(conn)
			})
			if err == nil || !strings.Contains(err.Error(), tt.wantErrText) {
				t.Fatalf("uploadProjectOverConn() error = %v, want substring %q", err, tt.wantErrText)
			}
		})
	}
}

func TestUploadProjectOverConnHonorsContextCancellation(t *testing.T) {
	client, server := net.Pipe()
	peerReady := make(chan struct{})
	releasePeer := make(chan struct{})
	go func() {
		defer server.Close()
		_, _ = readVsockJSONFrame(server)
		close(peerReady)
		<-releasePeer
	}()

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- uploadProjectOverConn(ctx, client, "project-1", "/workspace/project-1", []byte("archive"))
	}()

	<-peerReady
	cancel()
	err := <-result
	_ = client.Close()
	close(releasePeer)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("uploadProjectOverConn() error = %v, want context.Canceled", err)
	}
}

type uploadPeerResult struct {
	archive []byte
	err     error
}

func runSuccessfulUpload(t *testing.T, projectID string, archive []byte) []byte {
	t.Helper()
	client, server := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))
	peerResult := make(chan uploadPeerResult, 1)
	go func() {
		defer server.Close()
		received, err := serveSuccessfulUpload(server, projectID)
		peerResult <- uploadPeerResult{archive: received, err: err}
	}()

	err := uploadProjectOverConn(context.Background(), client, projectID, "/workspace/"+projectID, archive)
	_ = client.Close()
	result := <-peerResult
	if result.err != nil {
		t.Fatalf("fake guest upload failed: %v", result.err)
	}
	if err != nil {
		t.Fatalf("uploadProjectOverConn() error = %v", err)
	}
	return result.archive
}

func serveSuccessfulUpload(conn net.Conn, projectID string) ([]byte, error) {
	request, err := readVsockJSONFrame(conn)
	if err != nil {
		return nil, err
	}
	if request["kind"] != "upload_project" || request["project_id"] != projectID {
		return nil, fmt.Errorf("unexpected upload request: %#v", request)
	}
	if err := writeVsockJSONFrame(conn, map[string]any{
		"kind": "upload_started", "project_id": projectID, "status": "ready",
	}); err != nil {
		return nil, err
	}

	var archive bytes.Buffer
	for {
		frame, err := readVsockFrame(conn)
		if err != nil {
			return nil, err
		}
		if isUploadCompleteFrame(frame) {
			var complete map[string]any
			if err := json.Unmarshal(frame, &complete); err != nil {
				return nil, err
			}
			if complete["project_id"] != projectID {
				return nil, fmt.Errorf("upload_complete project_id = %v", complete["project_id"])
			}
			break
		}
		archive.Write(frame)
	}

	if err := writeVsockJSONFrame(conn, map[string]any{
		"kind": "upload_finished", "project_id": projectID, "status": "ok",
	}); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}

func runUploadAttempt(t *testing.T, peer func(net.Conn) error) error {
	t.Helper()
	client, server := net.Pipe()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))
	peerErr := make(chan error, 1)
	go func() {
		defer server.Close()
		peerErr <- peer(server)
	}()

	err := uploadProjectOverConn(context.Background(), client, "project-1", "/workspace/project-1", []byte("archive"))
	_ = client.Close()
	if peerErr := <-peerErr; peerErr != nil && err == nil {
		t.Fatalf("fake guest failed: %v", peerErr)
	}
	return err
}

func readUploadUntilComplete(conn net.Conn) error {
	for {
		frame, err := readVsockFrame(conn)
		if err != nil {
			return err
		}
		if isUploadCompleteFrame(frame) {
			return nil
		}
	}
}

func writeRawFrameLength(w io.Writer, length uint32) error {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], length)
	return writeFull(w, lenBuf[:])
}

func assertSingleTarFile(t *testing.T, archive []byte, name string, want []byte) {
	t.Helper()
	reader := tar.NewReader(bytes.NewReader(archive))
	header, err := reader.Next()
	if err != nil {
		t.Fatalf("read tar header: %v", err)
	}
	if header.Name != name {
		t.Fatalf("tar entry name = %q, want %q", header.Name, name)
	}
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read tar entry: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("tar entry contents differ: got %d bytes, want %d bytes", len(got), len(want))
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("next tar header error = %v, want io.EOF", err)
	}
}

type chunkReader struct {
	reader io.Reader
	max    int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(p) > r.max {
		p = p[:r.max]
	}
	return r.reader.Read(p)
}

type shortErrorWriter struct{}

func (shortErrorWriter) Write(p []byte) (int, error) {
	if len(p) > 1 {
		return 1, io.ErrShortWrite
	}
	return len(p), nil
}
