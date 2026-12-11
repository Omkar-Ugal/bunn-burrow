// Package protocol defines the client-to-daemon wire protocol for bunn-burrowd IPC.
// All messages are length-prefixed JSON frames over a Unix domain socket.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Request is a client-to-daemon request.
type Request struct {
	Kind            string            `json:"kind"`
	VMID            string            `json:"vm_id,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	WorkingDir      string            `json:"working_dir,omitempty"`
	TimeoutSeconds  int               `json:"timeout_seconds,omitempty"`
	KernelImage     string            `json:"kernel_image,omitempty"`
	RootFS          string            `json:"rootfs,omitempty"`
	WorkDir         string            `json:"workdir,omitempty"`
	VCPU            int64             `json:"vcpu,omitempty"`
	MemSizeMiB      int64             `json:"mem_size_mib,omitempty"`
	VsockCID        uint32            `json:"vsock_cid,omitempty"`
	TemplateID      string            `json:"template_id,omitempty"`
	Network         bool              `json:"network,omitempty"`
	DiskSize        int64             `json:"disk_size,omitempty"`
	DiskExpand      int64             `json:"disk_expand,omitempty"`
	NetworkBridge   string            `json:"network_bridge,omitempty"`
	NetworkCIDR     string            `json:"network_cidr,omitempty"`
	NetworkGateway  string            `json:"network_gateway,omitempty"`
	NetworkNATIface string            `json:"network_nat_iface,omitempty"`
	NetworkFirewall bool              `json:"network_firewall,omitempty"`
	NetworkMTU      int               `json:"network_mtu,omitempty"`
	NetworkDNS      []string          `json:"network_dns,omitempty"`
	SandboxRuntime  string            `json:"sandbox_runtime,omitempty"`
	SandboxTags     []string          `json:"sandbox_tags,omitempty"`
	Version         int               `json:"version,omitempty"`
	MaxFrameSize    int               `json:"max_frame_size,omitempty"`
	Data            interface{}       `json:"data,omitempty"`
	Rows            uint16            `json:"rows,omitempty"`
	Cols            uint16            `json:"cols,omitempty"`
	SessionID       string            `json:"session_id,omitempty"`
}

// Response is a daemon-to-client response.
type Response struct {
	Kind  string      `json:"kind"`
	VMID  string      `json:"vm_id,omitempty"`
	Data  interface{} `json:"data,omitempty"`
	Error string      `json:"error,omitempty"`
}

// Request kinds.
const (
	KindVMCreate          = "vm_create"
	KindVMStart           = "vm_start"
	KindVMStop            = "vm_stop"
	KindVMRestart         = "vm_restart"
	KindVMDestroy         = "vm_destroy"
	KindVMList            = "vm_list"
	KindVMInspect         = "vm_inspect"
	KindVMHealth          = "vm_health"
	KindVersion           = "version"
	KindStatus            = "status"
	KindShutdown          = "shutdown"
	KindHealth            = "health"
	KindStorageAllocate   = "storage_allocate"
	KindDiskExpand        = "disk_expand"
	KindNetworkAllocate   = "network_allocate"
	KindNetworkRelease    = "network_release"
	KindNetworkInspect    = "network_inspect"
	KindRecovery          = "recovery"
	KindSandboxCreate     = "sandbox_create"
	KindSandboxStart      = "sandbox_start"
	KindSandboxStop       = "sandbox_stop"
	KindSandboxPause      = "sandbox_pause"
	KindSandboxResume     = "sandbox_resume"
	KindSandboxDestroy    = "sandbox_destroy"
	KindSandboxList       = "sandbox_list"
	KindSandboxInspect    = "sandbox_inspect"
	KindSessionStart      = "session_start"
	KindSessionInput      = "session_input"
	KindSessionOutput     = "session_output"
	KindSessionResize     = "session_resize"
	KindSessionTerminate  = "session_terminate"
	KindSessionDetach     = "session_detach"
	KindSandboxExec       = "sandbox_exec"
	KindSnapshotCreate    = "snapshot_create"
	KindSnapshotRestore   = "snapshot_restore"
	KindSnapshotFork      = "snapshot_fork"
	KindImagePull         = "image_pull"
	KindImageList         = "image_list"
	KindImageInspect      = "image_inspect"
	KindImageDelete       = "image_delete"
	KindTemplateCreate    = "template_create"
	KindTemplateList      = "template_list"
	KindTemplateInspect   = "template_inspect"
	KindTemplateDelete    = "template_delete"
	KindVolumeCreate      = "volume_create"
	KindVolumeList        = "volume_list"
	KindVolumeInspect     = "volume_inspect"
	KindVolumeDelete      = "volume_delete"
	KindHelloRequest      = "protocol_hello"
	KindHelloResponse     = "protocol_hello_ack"
)

// Response kinds.
const (
	KindResponseOK     = "ok"
	KindResponseError  = "error"
	KindVMListResponse = "vm_list"
	KindVMInfo         = "vm_info"
	KindNetworkInfo    = "network_info"
	KindRecoveryReport = "recovery_report"
	KindSandboxInfo    = "sandbox_info"
)

// NewRequest creates a new request with the given kind.
func NewRequest(kind string) *Request {
	return &Request{Kind: kind}
}

// NewOKResponse creates a successful response.
func NewOKResponse(vmid string, data map[string]interface{}) *Response {
	return &Response{Kind: KindResponseOK, VMID: vmid, Data: data}
}

// NewErrorResponse creates an error response.
func NewErrorResponse(vmid string, err error) *Response {
	return &Response{Kind: KindResponseError, VMID: vmid, Error: err.Error()}
}

// WriteRequest writes a length-prefixed JSON request to the writer.
func WriteRequest(w io.Writer, req *Request) error {
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	var lenBuf [4]byte
	lenBuf[0] = byte(len(data) >> 24)
	lenBuf[1] = byte(len(data) >> 16)
	lenBuf[2] = byte(len(data) >> 8)
	lenBuf[3] = byte(len(data))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return fmt.Errorf("write request length: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write request payload: %w", err)
	}
	return nil
}

// ReadRequest reads a length-prefixed JSON request from the reader.
func ReadRequest(r io.Reader) (*Request, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("read request length: %w", err)
	}
	frameLen := int(lenBuf[0])<<24 | int(lenBuf[1])<<16 | int(lenBuf[2])<<8 | int(lenBuf[3])
	if frameLen == 0 || frameLen > 1<<20 {
		return nil, fmt.Errorf("invalid frame length: %d", frameLen)
	}
	payload := make([]byte, frameLen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read request payload: %w", err)
	}
	var req Request
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("decode request: %w", err)
	}
	return &req, nil
}

// WriteResponse writes a length-prefixed JSON response to the writer.
func WriteResponse(w io.Writer, resp *Response) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("marshal response: %w", err)
	}
	var lenBuf [4]byte
	lenBuf[0] = byte(len(data) >> 24)
	lenBuf[1] = byte(len(data) >> 16)
	lenBuf[2] = byte(len(data) >> 8)
	lenBuf[3] = byte(len(data))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return fmt.Errorf("write response length: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write response payload: %w", err)
	}
	return nil
}

// ReadResponse reads a length-prefixed JSON response from the reader.
func ReadResponse(r io.Reader) (*Response, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("read response length: %w", err)
	}
	frameLen := int(lenBuf[0])<<24 | int(lenBuf[1])<<16 | int(lenBuf[2])<<8 | int(lenBuf[3])
	if frameLen == 0 || frameLen > 1<<20 {
		return nil, fmt.Errorf("invalid frame length: %d", frameLen)
	}
	payload := make([]byte, frameLen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read response payload: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(payload, &resp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &resp, nil
}

// UnmarshalRequest unmarshals a JSON request from bytes.
func UnmarshalRequest(data []byte) (*Request, error) {
	var req Request
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, fmt.Errorf("unmarshal request: %w", err)
	}
	return &req, nil
}

// HelloRequest is the client-to-daemon protocol handshake request.
type HelloRequest struct {
	Version      int `json:"version"`
	MaxFrameSize int `json:"max_frame_size,omitempty"`
}

// HelloResponse is the daemon-to-client handshake response.
type HelloResponse struct {
	Version      int    `json:"version"`
	MaxFrameSize int    `json:"max_frame_size,omitempty"`
	DaemonID     string `json:"daemon_id,omitempty"`
}

// SessionConfig represents configuration for a terminal session.
type SessionConfig struct {
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	Env        []string `json:"env,omitempty"`
	WorkingDir string   `json:"workdir,omitempty"`
	Rows       uint16   `json:"rows,omitempty"`
	Cols       uint16   `json:"cols,omitempty"`
}

// SessionInfo describes a session managed by the daemon.
type SessionInfo struct {
	ID        string `json:"session_id"`
	VMID      string `json:"vm_id"`
	SandboxID string `json:"sandbox_id"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// SessionOutput is a chunk of terminal output from a session.
type SessionOutput struct {
	SessionID string `json:"session_id"`
	Stream    string `json:"stream"`
	Data      string `json:"data"`
}

// SessionFinished is the response payload for session termination.
type SessionFinished struct {
	ExitCode int    `json:"exit_code"`
	Status   string `json:"status"`
}

// ExecutionOutput is a chunk of command execution output.
type ExecutionOutput struct {
	ExecutionID string `json:"execution_id"`
	Stream      string `json:"stream"`
	Data        string `json:"data"`
}

// ExecutionFinished is the final execution result.
type ExecutionFinished struct {
	ExecutionID string `json:"execution_id"`
	ExitCode    int    `json:"exit_code"`
	Status      string `json:"status"`
}

// SnapshotInfo describes a snapshot managed by the daemon.
type SnapshotInfo struct {
	ID              string `json:"id"`
	SourceVM        string `json:"source_vm"`
	SnapshotPath    string `json:"snapshot_path"`
	MemFilePath     string `json:"mem_file_path"`
	OverlayPath     string `json:"overlay_path,omitempty"`
	TemplateID      string `json:"template_id,omitempty"`
	Status          string `json:"status"`
	CreatedAt       string `json:"created_at"`
	ConsistencyMode string `json:"consistency_mode,omitempty"`
	VCPU            int64  `json:"vcpu"`
	MemSizeMiB      int64  `json:"mem_size_mib"`
	VsockCID        uint32 `json:"vsock_cid"`
	KernelImage     string `json:"kernel_image"`
	BootArgs        string `json:"boot_args"`
}

// SessionListResponse is the response payload for session_list.
type SessionListResponse struct {
	Sessions []*SessionInfo `json:"sessions"`
}

// SandboxInfo describes a sandbox managed by the daemon.
type SandboxInfo struct {
	ID         string `json:"sandbox_id"`
	VMID       string `json:"vm_id"`
	State      string `json:"state"`
	GuestReady bool   `json:"guest_ready"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// SandboxListResponse is the response payload for sandbox_list.
type SandboxListResponse struct {
	Sandboxes []*SandboxInfo `json:"sandboxes"`
}

// NetworkInfo describes network configuration for a VM.
type NetworkInfo struct {
	VMID      string `json:"vm_id"`
	Allocated bool   `json:"allocated"`
	TapName   string `json:"tap_name"`
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Gateway   string `json:"gateway"`
	Bridge    string `json:"bridge"`
	CIDR      string `json:"cidr"`
	Subnet    string `json:"subnet"`
	MTU       int    `json:"mtu"`
	Firewall  bool   `json:"firewall"`
}

// ImageInfo describes an image managed by the daemon.
type ImageInfo struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Format       string            `json:"format"`
	SizeBytes    int64             `json:"size_bytes"`
	Path         string            `json:"path"`
	Checksum     string            `json:"checksum"`
	State        string            `json:"state"`
	CreatedAt    string            `json:"created_at"`
	Architecture string            `json:"architecture,omitempty"`
	OS           string            `json:"os,omitempty"`
	Description  string            `json:"description,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
}

// ImageListResponse is the response payload for image_list.
type ImageListResponse struct {
	Images []*ImageInfo `json:"images"`
}

// TemplateInfo describes a template managed by the daemon.
type TemplateInfo struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	ImageID        string            `json:"image_id,omitempty"`
	ImageVersion   string            `json:"image_version,omitempty"`
	DefaultCmd     string            `json:"default_cmd,omitempty"`
	DefaultArgs    []string          `json:"default_args,omitempty"`
	DefaultEnv     []string          `json:"default_env,omitempty"`
	DefaultDir     string            `json:"default_dir,omitempty"`
	DefaultVCPU    int64             `json:"default_vcpu,omitempty"`
	DefaultMemMiB  int64             `json:"default_mem_mib,omitempty"`
	DefaultNetwork bool              `json:"default_network,omitempty"`
	BaseImage      string            `json:"base_image,omitempty"`
	RootfsPath     string            `json:"rootfs_path,omitempty"`
	RootfsFormat   string            `json:"rootfs_format,omitempty"`
	Architecture   string            `json:"architecture,omitempty"`
	CreatedAt      string            `json:"created_at"`
	Labels         map[string]string `json:"labels,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// TemplateListResponse is the response payload for template_list.
type TemplateListResponse struct {
	Templates []*TemplateInfo `json:"templates"`
}

// VolumeInfo describes a volume managed by the daemon.
type VolumeInfo struct {
	ID             string            `json:"id"`
	SizeBytes      int64             `json:"size_bytes"`
	Format         string            `json:"format"`
	Path           string            `json:"path"`
	State          string            `json:"state"`
	CreatedAt      string            `json:"created_at"`
	AttachedVMID   string            `json:"attached_vm_id,omitempty"`
	AttachedDevice string            `json:"attached_device,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
}

// VolumeListResponse is the response payload for volume_list.
type VolumeListResponse struct {
	Volumes []*VolumeInfo `json:"volumes"`
}

var _ = binary.BigEndian.Uint32
var _ = errors.New
