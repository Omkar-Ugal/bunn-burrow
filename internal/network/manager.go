package network

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"

	"github.com/Omkar-Ugal/bunn-burrow/internal/observability"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/attribute"
)

// Manager manages VM networking: IPAM, TAP devices, bridge, firewall, NAT.
type Manager struct {
	mu       sync.Mutex
	cfg      Config
	ipam     *IPAM
	gateway  net.IP
	tapMgr   tapOperations
	bridge   bridgeOperations
	firewall firewallOperations
	logger   *logrus.Entry
	slogger  *slog.Logger
	metrics  *observability.Metrics
	tracing  *observability.TracingProvider

	networks map[string]*Network // vmID -> Network
	ready    bool
}

type tapOperations interface {
	Create(name string, mac net.HardwareAddr, mtu int) error
	CreateForNetwork(name string, mac net.HardwareAddr, mtu int, ip net.IP) error
	Delete(name string) error
	Reconcile() error
}

type bridgeOperations interface {
	Ensure(ip net.IP, subnet *net.IPNet) error
	AddPort(tapName string) error
	Delete() error
	deleteIfCreated() error
}

type firewallOperations interface {
	Install() error
	Remove() error
}

// NewManager creates a network Manager from the given config.
func NewManager(cfg Config, logger *logrus.Entry) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate network config: %w", err)
	}
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	logger = logger.WithField("component", "network")
	if cfg.MTU == 0 {
		cfg.MTU = 1500
	}
	if cfg.Enabled && len(cfg.DNS) == 0 {
		var err error
		cfg.DNS, err = hostDNSServers()
		if err != nil {
			return nil, fmt.Errorf("resolve guest DNS servers: %w", err)
		}
	}
	for i, server := range cfg.DNS {
		if server.To4() == nil {
			return nil, fmt.Errorf("DNS server %q is not an IPv4 address", server)
		}
		cfg.DNS[i] = append(net.IP(nil), server.To4()...)
	}

	m := &Manager{
		cfg:      cfg,
		logger:   logger,
		slogger:  observability.NewSlogFromLogrus(logger).With("component", "network"),
		networks: make(map[string]*Network),
	}

	if cfg.Enabled {
		ipam, err := NewIPAM(cfg.CIDR)
		if err != nil {
			return nil, fmt.Errorf("create IPAM: %w", err)
		}
		gateway, err := networkGateway(cfg.Gateway, ipam.Network())
		if err != nil {
			return nil, err
		}
		if err := ipam.Reserve(gateway.String()); err != nil {
			return nil, fmt.Errorf("reserve gateway address: %w", err)
		}
		m.ipam = ipam
		m.gateway = gateway
		m.tapMgr = NewTapManager(logger)
		m.bridge = NewBridgeManager(cfg.Bridge, logger)
		firewall := NewFirewall(cfg.Bridge, ipam.Network().String(), cfg.NATInterface, logger)
		firewall.SetDNSServers(cfg.DNS)
		m.firewall = firewall
	}

	return m, nil
}

// SetObservability configures structured logging, metrics, and tracing for
// the network manager and its subcomponents.
func (m *Manager) SetObservability(logger *slog.Logger, metrics *observability.Metrics, tracing *observability.TracingProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if logger != nil {
		m.slogger = logger.With("component", "network")
		if bm, ok := m.bridge.(*BridgeManager); ok && bm != nil {
			bm.slogger = logger.With("component", "network-bridge")
		}
		if tm, ok := m.tapMgr.(*TapManager); ok && tm != nil {
			tm.slogger = logger.With("component", "network-tap")
		}
		if fw, ok := m.firewall.(*Firewall); ok && fw != nil {
			fw.slogger = logger.With("component", "network-firewall")
		}
	}
	m.metrics = metrics
	m.tracing = tracing
}

// Enable returns whether networking is enabled.
func (m *Manager) Enable() bool { return m.cfg.Enabled }

// Config returns a copy of the network configuration.
func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg := m.cfg
	if cfg.DNS != nil {
		cfg.DNS = cloneIPs(cfg.DNS)
	}
	return cfg
}

// Initialize sets up shared networking resources (bridge, firewall, NAT).
// Call once before managing VM networks.
func (m *Manager) Initialize() error {
	return m.InitializeContext(context.Background())
}

// InitializeContext sets up shared networking resources with trace propagation.
func (m *Manager) InitializeContext(ctx context.Context) error {
	if !m.cfg.Enabled {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	return m.initializeLocked(ctx)
}

func (m *Manager) initializeLocked(ctx context.Context) (retErr error) {
	if m.ready {
		return nil
	}

	ctx, span := m.tracing.StartSpan(ctx, "network.initialize")
	span.SetAttributes(
		attribute.String("network.bridge", m.cfg.Bridge),
		attribute.String("network.cidr", m.cfg.CIDR),
	)
	defer func() {
		if retErr != nil {
			observability.RecordError(span, retErr)
		}
		m.metrics.RecordNetworkOp("initialize", retErr)
		span.End()
	}()

	if err := m.tapMgr.Reconcile(); err != nil {
		return fmt.Errorf("recover stale TAPs: %w", err)
	}
	if err := m.bridge.Ensure(m.gateway, m.ipam.Network()); err != nil {
		if cleanupErr := m.bridge.deleteIfCreated(); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove partially initialized bridge: %w", cleanupErr))
		}
		return fmt.Errorf("ensure bridge: %w", err)
	}

	if m.cfg.Firewall {
		if err := m.firewall.Install(); err != nil {
			if cleanupErr := m.firewall.Remove(); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove firewall after installation failure: %w", cleanupErr))
			}
			if cleanupErr := m.bridge.deleteIfCreated(); cleanupErr != nil {
				err = errors.Join(err, fmt.Errorf("remove bridge after firewall installation failure: %w", cleanupErr))
			}
			return fmt.Errorf("install firewall: %w", err)
		}
	}

	m.ready = true
	m.slogger.InfoContext(ctx, "network manager initialized",
		"bridge", m.cfg.Bridge, "cidr", m.cfg.CIDR, "gateway", m.gateway.String())
	return nil
}

// Shutdown releases shared networking resources.
func (m *Manager) Shutdown() error {
	return m.ShutdownContext(context.Background())
}

// ShutdownContext releases shared networking resources with trace propagation.
func (m *Manager) ShutdownContext(ctx context.Context) (retErr error) {
	if !m.cfg.Enabled {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.ready {
		return nil
	}
	if len(m.networks) > 0 {
		return fmt.Errorf("cannot shut down network manager while %d VM networks are allocated", len(m.networks))
	}

	ctx, span := m.tracing.StartSpan(ctx, "network.shutdown")
	span.SetAttributes(attribute.String("network.bridge", m.cfg.Bridge))
	defer func() {
		if retErr != nil {
			observability.RecordError(span, retErr)
			m.slogger.ErrorContext(ctx, "network manager shutdown failed", "bridge", m.cfg.Bridge, "error", retErr)
		}
		m.metrics.RecordNetworkOp("shutdown", retErr)
		span.End()
	}()

	var errs []error
	if m.cfg.Firewall {
		if err := m.firewall.Remove(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := m.bridge.deleteIfCreated(); err != nil {
		errs = append(errs, err)
	}

	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	m.ready = false
	m.slogger.InfoContext(ctx, "network manager shut down", "bridge", m.cfg.Bridge)
	return nil
}

// Reconcile reconciles shared network resources after a daemon restart.
// It recovers stale TAP devices and re-ensures the bridge and firewall.
// Safe to call multiple times.
func (m *Manager) Reconcile() (retErr error) {
	if !m.cfg.Enabled {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	defer func() {
		m.metrics.RecordNetworkOp("reconcile", retErr)
	}()

	if err := m.tapMgr.Reconcile(); err != nil {
		return fmt.Errorf("recover stale TAPs: %w", err)
	}

	if err := m.bridge.Ensure(m.gateway, m.ipam.Network()); err != nil {
		return fmt.Errorf("ensure bridge: %w", err)
	}

	if m.cfg.Firewall {
		if err := m.firewall.Install(); err != nil {
			return fmt.Errorf("install firewall: %w", err)
		}
	}

	m.ready = true
	m.slogger.Info("network reconciliation completed")
	return nil
}

// Allocate creates network resources for a VM: allocates IP, creates TAP,
// attaches it to the bridge, and enables bridge port isolation.
func (m *Manager) Allocate(vmID string) (*Network, error) {
	return m.AllocateContext(context.Background(), vmID)
}

// AllocateContext allocates network resources for a VM with trace propagation.
func (m *Manager) AllocateContext(ctx context.Context, vmID string) (_ *Network, retErr error) {
	if !m.cfg.Enabled {
		return nil, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	ctx, span := m.tracing.StartSpan(ctx, "network.allocate")
	span.SetAttributes(attribute.String("vm.id", vmID), attribute.String("network.bridge", m.cfg.Bridge))
	defer func() {
		if retErr != nil {
			observability.RecordError(span, retErr)
			m.slogger.ErrorContext(ctx, "network allocation failed", "vm_id", vmID, "error", retErr)
		}
		m.metrics.RecordNetworkOp("allocate", retErr)
		span.End()
	}()

	if _, exists := m.networks[vmID]; exists {
		return nil, fmt.Errorf("network already allocated for VM %q", vmID)
	}

	if !m.ready {
		if err := m.initializeLocked(ctx); err != nil {
			return nil, fmt.Errorf("initialize network: %w", err)
		}
	}

	ipStr, err := m.ipam.Allocate()
	if err != nil {
		return nil, fmt.Errorf("allocate IP for VM %q: %w", vmID, err)
	}
	ip := net.ParseIP(ipStr)

	var ipNet *net.IPNet
	tapName := tapNameForVM(vmID)
	mac := MAC(vmID)
	if err := m.tapMgr.CreateForNetwork(tapName, mac, m.cfg.MTU, ip); err != nil {
		m.ipam.Release(ipStr)
		return nil, fmt.Errorf("create TAP for VM %q: %w", vmID, err)
	}

	if err := m.bridge.AddPort(tapName); err != nil {
		cleanupErr := m.tapMgr.Delete(tapName)
		m.ipam.Release(ipStr)
		return nil, fmt.Errorf("attach TAP to bridge for VM %q: %w", vmID, errors.Join(err, cleanupErr))
	}
	ipNet = m.ipam.Network()

	n := &Network{
		VMID:      vmID,
		TapName:   tapName,
		MAC:       mac,
		IP:        ip,
		Gateway:   append(net.IP(nil), m.gateway...),
		DNS:       cloneIPs(m.cfg.DNS),
		IfaceID:   "eth0",
		Interface: "eth0",
		MTU:       m.cfg.MTU,
		Subnet:    ipNet,
	}
	m.networks[vmID] = n

	m.slogger.InfoContext(ctx, "network allocated for VM",
		"vm_id", vmID, "tap", tapName, "ip", ip.String(), "gateway", m.gateway.String(), "mac", mac.String())
	return n, nil
}

func cloneIPs(addresses []net.IP) []net.IP {
	cloned := make([]net.IP, len(addresses))
	for i, address := range addresses {
		cloned[i] = append(net.IP(nil), address...)
	}
	return cloned
}

func hostDNSServers() ([]net.IP, error) {
	var errs []error
	for _, path := range []string{"/etc/resolv.conf", "/run/systemd/resolve/resolv.conf"} {
		file, err := os.Open(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("open %s: %w", path, err))
			continue
		}
		servers, parseErr := parseResolverConfig(file)
		closeErr := file.Close()
		if err := errors.Join(parseErr, closeErr); err != nil {
			errs = append(errs, fmt.Errorf("read %s: %w", path, err))
			continue
		}
		if len(servers) > 0 {
			return servers, nil
		}
		errs = append(errs, fmt.Errorf("%s contains no usable IPv4 nameservers", path))
	}
	return nil, errors.Join(errs...)
}

func parseResolverConfig(reader io.Reader) ([]net.IP, error) {
	var servers []net.IP
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1]).To4()
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		servers = append(servers, append(net.IP(nil), ip...))
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("no usable IPv4 nameservers found")
	}
	return servers, nil
}

func networkGateway(configured net.IP, subnet *net.IPNet) (net.IP, error) {
	var gateway net.IP
	if configured != nil {
		gateway = configured.To4()
		if gateway == nil {
			return nil, fmt.Errorf("gateway %q is not an IPv4 address", configured)
		}
		gateway = append(net.IP(nil), gateway...)
	} else {
		gateway = append(net.IP(nil), subnet.IP.To4()...)
		gateway[len(gateway)-1]++
	}
	if !subnet.Contains(gateway) {
		return nil, fmt.Errorf("gateway %s is outside network %s", gateway, subnet)
	}
	return gateway, nil
}

// Release frees network resources for a VM.
func (m *Manager) Release(vmID string) error {
	return m.ReleaseContext(context.Background(), vmID)
}

// ReleaseContext frees network resources for a VM with trace propagation.
func (m *Manager) ReleaseContext(ctx context.Context, vmID string) (retErr error) {
	if !m.cfg.Enabled {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	n, exists := m.networks[vmID]
	if !exists {
		return nil
	}

	ctx, span := m.tracing.StartSpan(ctx, "network.release")
	span.SetAttributes(attribute.String("vm.id", vmID), attribute.String("network.tap", n.TapName))
	defer func() {
		if retErr != nil {
			observability.RecordError(span, retErr)
			m.slogger.ErrorContext(ctx, "network release failed", "vm_id", vmID, "tap", n.TapName, "error", retErr)
		}
		m.metrics.RecordNetworkOp("release", retErr)
		span.End()
	}()

	var errs []error
	if err := m.tapMgr.Delete(n.TapName); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("release VM %q network: %w", vmID, err)
	}

	delete(m.networks, vmID)
	m.ipam.Release(n.IP.String())

	m.slogger.InfoContext(ctx, "network released for VM",
		"vm_id", vmID, "tap", n.TapName, "ip", n.IP.String())
	return nil
}

// Get returns the network for a VM, or nil if none allocated.
func (m *Manager) Get(vmID string) *Network {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.networks[vmID]
}

// bridgeName returns the configured bridge name.
func (c Config) bridgeName() string {
	return c.Bridge
}

// tapNameForVM derives a TAP device name from a VM ID.
func tapNameForVM(vmID string) string {
	name := "tap-" + vmID
	if validInterfaceCharacters(vmID) {
		if len(name) <= 15 {
			return name
		}
		hash := sha256.Sum256([]byte(vmID))
		return "tap-" + vmID[:5] + hex.EncodeToString(hash[:3])
	}
	hash := sha256.Sum256([]byte(vmID))
	return "tap-" + hex.EncodeToString(hash[:5])
}

func validInterfaceCharacters(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		if !(char >= 'a' && char <= 'z') &&
			!(char >= 'A' && char <= 'Z') &&
			!(char >= '0' && char <= '9') &&
			char != '_' && char != '-' && char != '.' {
			return false
		}
	}
	return true
}
