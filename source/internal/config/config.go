package config

// External configuration contract: docs/configuration.md.
//
// Precedence (Week 8): an explicit command-line flag, then the environment
// variable, then the documented default. Two validation modes:
//
//   - local (default): the CW1 policy. Every listen and peer address must be
//     loopback. This stays the safe default for running on a laptop.
//   - container (NODE_MODE=container): listen addresses may bind all
//     interfaces (0.0.0.0:port) inside the container. Advertised addresses and
//     peer seeds must name a lab service (single DNS label such as node-b) or
//     loopback, never 0.0.0.0. DATA_DIR is required.
//
// An address in configuration is never authorisation to contact a host. Peers
// are authenticated by certificate from Week 9.

import (
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ModeLocal     = "local"
	ModeContainer = "container"
)

// Config is process-local. Ports must differ between simultaneously running nodes.
type Config struct {
	ID      string
	HTTP    string
	TCP     string
	UDP     string
	GRPC    string
	Seed    string
	Timeout time.Duration
	// Week 6: TCP addresses of peers that receive this node's file.added events.
	EventPeers []string
	// Week 7: storage. DataDir is owned by exactly one node process.
	DataDir      string
	MaxFileBytes int64
	ImportDir    string
	// Week 8: deployment.
	Mode          string
	HTTPAdvertise string   // URL other nodes and clients use, e.g. http://node-a:8080
	GRPCAdvertise string   // host:port other nodes dial, e.g. node-a:9090
	PeerSeeds     []string // initial candidate peer gRPC endpoints, e.g. node-b:9090
	// Week 9: security. With SecurityMode "required" every listener that
	// carries application data uses TLS; there is no plaintext fallback.
	SecurityMode      string
	TLSCertFile       string
	TLSKeyFile        string
	CAFile            string
	JWTKeyFile        string // HS256 shared key (Week 9 teaching contract)
	JWTPublicKeyFile  string // ES256 public key: nodes verify tokens but cannot create them
	RevocationFile    string // revoked certificate serials, re-read while running
	JWTIssuer         string
	JWTAudience       string
	PeerHTTP          string // private mTLS listener for peers, e.g. 0.0.0.0:9444
	PeerHTTPAdvertise string // e.g. https://node-a:9444
	// Week 10: membership and synchronisation (secure mode with a peer listener).
	AllowedPeers   []string      // enrolled peer IDs; empty = any identity the lab CA issued
	GossipInterval time.Duration // announcement period
	PeerTTL        time.Duration // a member not heard from for this long expires
	SyncInterval   time.Duration // periodic anti-entropy round
	SyncWorkers    int           // concurrent peer reconciliations
	// Week 6 demonstration only: when > 0, a third file.added subscriber
	// waits this long per event, so its bounded queue fills and drops newest
	// on a live node. 0 (the default) disables it. Bounded to 0..5s.
	DemoSlowConsumer time.Duration
}

const (
	SecurityOff      = "off"
	SecurityRequired = "required"
)

// Secure reports whether Week 9 transport security and tokens are enforced.
func (c Config) Secure() bool { return c.SecurityMode == SecurityRequired }

// DefaultMaxFileBytes bounds one stored file (8 MiB).
const DefaultMaxFileBytes = 8 << 20

// envNames maps each flag to its environment variable (docs/configuration.md).
var envNames = map[string]string{
	"id": "NODE_ID", "http": "HTTP_ADDR", "tcp": "TCP_ADDR", "udp": "UDP_ADDR", "grpc": "GRPC_ADDR",
	"timeout": "NODE_TIMEOUT", "event-peers": "EVENT_PEERS", "data-dir": "DATA_DIR",
	"max-file-bytes": "MAX_FILE_BYTES", "import-dir": "IMPORT_DIR", "mode": "NODE_MODE",
	"http-advertise": "HTTP_ADVERTISE", "grpc-advertise": "GRPC_ADVERTISE", "peer-seeds": "PEER_SEEDS",
	"security-mode": "SECURITY_MODE", "tls-cert": "TLS_CERT_FILE", "tls-key": "TLS_KEY_FILE", "ca": "CA_FILE",
	"jwt-key": "JWT_KEY_FILE", "jwt-public-key": "JWT_PUBLIC_KEY_FILE", "revoked": "REVOKED_FILE", "jwt-issuer": "JWT_ISSUER", "jwt-audience": "JWT_AUDIENCE",
	"peer-http": "PEER_HTTP_ADDR", "peer-http-advertise": "PEER_HTTP_ADVERTISE",
	"allowed-peers": "ALLOWED_PEERS", "gossip-interval": "GOSSIP_INTERVAL", "peer-ttl": "PEER_TTL",
	"sync-interval": "SYNC_INTERVAL", "sync-workers": "SYNC_WORKERS",
	"demo-slow-consumer": "DEMO_SLOW_CONSUMER",
}

// Parse reads flags and the process environment.
func Parse(args []string, out io.Writer) (Config, error) {
	return ParseEnv(args, out, os.LookupEnv)
}

// ParseEnv is Parse with an injectable environment, for tests.
func ParseEnv(args []string, out io.Writer, lookup func(string) (string, bool)) (Config, error) {
	var c Config
	f := flag.NewFlagSet("node", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&c.ID, "id", "node-a", "unique node ID [NODE_ID]")
	f.StringVar(&c.HTTP, "http", "127.0.0.1:8081", "HTTP listen address [HTTP_ADDR]")
	f.StringVar(&c.TCP, "tcp", "", "Week 4: TCP address; empty disables [TCP_ADDR]")
	f.StringVar(&c.UDP, "udp", "", "Week 4: UDP address; empty disables [UDP_ADDR]")
	f.StringVar(&c.GRPC, "grpc", "", "Week 5: gRPC address; empty disables [GRPC_ADDR]")
	f.StringVar(&c.Seed, "seed", "", "Week 3 metadata-only seed; replaced in Week 7 by -import-dir")
	f.DurationVar(&c.Timeout, "timeout", 2*time.Second, "network operation timeout [NODE_TIMEOUT]")
	eventPeers := f.String("event-peers", "", "Week 6: comma-separated peer TCP addresses for event notifications [EVENT_PEERS]")
	f.StringVar(&c.DataDir, "data-dir", "", "Week 7: node-owned data directory; empty = ephemeral temp dir (local mode only) [DATA_DIR]")
	f.Int64Var(&c.MaxFileBytes, "max-file-bytes", DefaultMaxFileBytes, "Week 7: maximum size of one stored file [MAX_FILE_BYTES]")
	f.StringVar(&c.ImportDir, "import-dir", "", "Week 7: import regular files from this directory at startup [IMPORT_DIR]")
	f.StringVar(&c.Mode, "mode", ModeLocal, "Week 8: local or container [NODE_MODE]")
	f.StringVar(&c.HTTPAdvertise, "http-advertise", "", "Week 8: advertised HTTP URL, e.g. http://node-a:8080 [HTTP_ADVERTISE]")
	f.StringVar(&c.GRPCAdvertise, "grpc-advertise", "", "Week 8: advertised gRPC host:port, e.g. node-a:9090 [GRPC_ADVERTISE]")
	seeds := f.String("peer-seeds", "", "Week 8: comma-separated candidate peer endpoints [PEER_SEEDS]")
	f.StringVar(&c.SecurityMode, "security-mode", SecurityOff, "Week 9: off (CW1 plaintext lab) or required [SECURITY_MODE]")
	f.StringVar(&c.TLSCertFile, "tls-cert", "", "Week 9: this node's certificate (PEM) [TLS_CERT_FILE]")
	f.StringVar(&c.TLSKeyFile, "tls-key", "", "Week 9: this node's private key (PEM) [TLS_KEY_FILE]")
	f.StringVar(&c.CAFile, "ca", "", "Week 9: trusted lab CA bundle (PEM) [CA_FILE]")
	f.StringVar(&c.JWTKeyFile, "jwt-key", "", "Week 9: HS256 verification key file, at least 32 bytes [JWT_KEY_FILE]")
	f.StringVar(&c.JWTPublicKeyFile, "jwt-public-key", "", "ES256 token verification key (PEM PUBLIC KEY); use instead of -jwt-key [JWT_PUBLIC_KEY_FILE]")
	f.StringVar(&c.RevocationFile, "revoked", "", "revoked certificate serial numbers (hex, one per line); empty = none [REVOKED_FILE]")
	f.StringVar(&c.JWTIssuer, "jwt-issuer", "cw2-lab", "Week 9: required token issuer [JWT_ISSUER]")
	f.StringVar(&c.JWTAudience, "jwt-audience", "cw2-api", "Week 9: required token audience [JWT_AUDIENCE]")
	f.StringVar(&c.PeerHTTP, "peer-http", "", "Week 9: private mTLS peer listener; empty disables [PEER_HTTP_ADDR]")
	f.StringVar(&c.PeerHTTPAdvertise, "peer-http-advertise", "", "Week 9: advertised peer URL, e.g. https://node-a:9444 [PEER_HTTP_ADVERTISE]")
	allowed := f.String("allowed-peers", "", "Week 10: comma-separated enrolled peer IDs; empty = any lab-CA identity [ALLOWED_PEERS]")
	f.DurationVar(&c.GossipInterval, "gossip-interval", time.Second, "Week 10: membership announcement period [GOSSIP_INTERVAL]")
	f.DurationVar(&c.PeerTTL, "peer-ttl", 4*time.Second, "Week 10: expire a silent member after this long [PEER_TTL]")
	f.DurationVar(&c.SyncInterval, "sync-interval", 5*time.Second, "Week 10: anti-entropy period [SYNC_INTERVAL]")
	f.IntVar(&c.SyncWorkers, "sync-workers", 2, "Week 10: concurrent peer reconciliations, 1-8 [SYNC_WORKERS]")
	f.DurationVar(&c.DemoSlowConsumer, "demo-slow-consumer", 0, "Week 6 demo: per-event delay of an extra slow subscriber; 0 disables, at most 5s [DEMO_SLOW_CONSUMER]")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	if len(f.Args()) != 0 {
		return c, fmt.Errorf("unexpected arguments: %v", f.Args())
	}
	explicit := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { explicit[fl.Name] = true })
	for name, env := range envNames {
		if explicit[name] {
			continue // an explicit flag wins over the environment
		}
		if v, ok := lookup(env); ok && v != "" {
			if err := f.Set(name, v); err != nil {
				return c, fmt.Errorf("environment %s: %w", env, err)
			}
		}
	}
	c.EventPeers = SplitList(*eventPeers)
	c.PeerSeeds = SplitList(*seeds)
	c.AllowedPeers = SplitList(*allowed)
	return c, c.Validate()
}

// ValidID and ValidAddress are small supplied helpers, also reused by later models.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func ValidID(s string) bool { return idPattern.MatchString(s) }

func splitPort(s string) (string, bool) {
	h, p, e := net.SplitHostPort(s)
	if e != nil || h == "" {
		return "", false
	}
	n, e := strconv.Atoi(p)
	return h, e == nil && n >= 1 && n <= 65535
}

func isLoopback(h string) bool {
	return h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback())
}

// ValidAddress is the CW1 local policy: loopback host:port only.
func ValidAddress(s string) bool {
	h, ok := splitPort(s)
	// Restrict this teaching scaffold to loopback. This is not authentication.
	return ok && isLoopback(h)
}

// servicePattern is a single lower-case DNS label (a Compose service name).
var servicePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidPeerAddress accepts loopback or a lab service name (e.g. node-b:9090).
// It rejects other IP addresses, multi-label names and 0.0.0.0. Syntax only:
// it never authorises contacting a host.
func ValidPeerAddress(s string) bool {
	h, ok := splitPort(s)
	return ok && (isLoopback(h) || (net.ParseIP(h) == nil && servicePattern.MatchString(h)))
}

// ValidListenAddress (container mode) accepts an explicit IP, including the
// unspecified address 0.0.0.0 or [::], or a loopback name.
func ValidListenAddress(s string) bool {
	h, ok := splitPort(s)
	return ok && (net.ParseIP(h) != nil || h == "localhost")
}

func (c Config) mode() string {
	if c.Mode == "" {
		return ModeLocal
	}
	return c.Mode
}

func (c Config) Validate() error {
	if !ValidID(c.ID) {
		return fmt.Errorf("invalid id %q: use 1-32 letters, digits, '_' or '-'", c.ID)
	}
	mode := c.mode()
	if mode != ModeLocal && mode != ModeContainer {
		return fmt.Errorf("invalid mode %q: use %s or %s", c.Mode, ModeLocal, ModeContainer)
	}
	listenOK, listenHint := ValidAddress, "a loopback host:port such as 127.0.0.1:8081"
	peerOK, peerHint := ValidAddress, "a loopback host:port"
	if mode == ModeContainer {
		listenOK, listenHint = ValidListenAddress, "an IP host:port such as 0.0.0.0:8080"
		peerOK, peerHint = ValidPeerAddress, "a service host:port such as node-b:9090"
	}
	if !listenOK(c.HTTP) {
		return fmt.Errorf("invalid http address %q: need %s", c.HTTP, listenHint)
	}
	if c.Timeout <= 0 || c.Timeout > 30*time.Second {
		return fmt.Errorf("invalid timeout %v: must be greater than 0 and at most 30s", c.Timeout)
	}
	optional := []struct{ name, value string }{
		{"tcp", c.TCP}, {"udp", c.UDP}, {"grpc", c.GRPC},
	}
	for _, o := range optional {
		if o.value != "" && !listenOK(o.value) {
			return fmt.Errorf("invalid %s address %q: leave empty or use %s", o.name, o.value, listenHint)
		}
	}
	if c.Seed != "" {
		return fmt.Errorf("-seed (metadata without content) was replaced in Week 7 by -import-dir")
	}
	// 0 means "use DefaultMaxFileBytes" (see EffectiveMaxFileBytes).
	if c.MaxFileBytes < 0 || c.MaxFileBytes > 1<<30 {
		return fmt.Errorf("invalid max-file-bytes %d: 1..1073741824", c.MaxFileBytes)
	}
	if c.DemoSlowConsumer < 0 || c.DemoSlowConsumer > 5*time.Second {
		return fmt.Errorf("invalid demo-slow-consumer %v: 0 (off) to 5s", c.DemoSlowConsumer)
	}
	if len(c.EventPeers) > 8 {
		return fmt.Errorf("too many event peers: at most 8")
	}
	for _, p := range c.EventPeers {
		if !peerOK(p) {
			return fmt.Errorf("invalid event peer %q: use %s", p, peerHint)
		}
	}
	if c.HTTPAdvertise != "" {
		if err := validAdvertiseURL(c.HTTPAdvertise); err != nil {
			return fmt.Errorf("invalid http-advertise %q: %v", c.HTTPAdvertise, err)
		}
	}
	if c.GRPCAdvertise != "" && !ValidPeerAddress(c.GRPCAdvertise) {
		return fmt.Errorf("invalid grpc-advertise %q: need a service or loopback host:port, never 0.0.0.0", c.GRPCAdvertise)
	}
	if len(c.PeerSeeds) > 16 {
		return fmt.Errorf("too many peer seeds: at most 16")
	}
	for _, s := range c.PeerSeeds {
		if err := ValidSeed(s); err != nil {
			return fmt.Errorf("invalid peer seed %q: %v", s, err)
		}
	}
	if err := c.validateSecurity(listenOK, listenHint); err != nil {
		return err
	}
	if err := c.validateSync(); err != nil {
		return err
	}
	if mode == ModeContainer {
		if c.DataDir == "" {
			return fmt.Errorf("container mode requires DATA_DIR (a volume owned by this node)")
		}
		if c.GRPC != "" && c.GRPCAdvertise == "" {
			return fmt.Errorf("container mode with gRPC requires GRPC_ADVERTISE (listen address %s is not reachable by peers)", c.GRPC)
		}
	}
	return nil
}

// validateSecurity fails closed: "required" with any missing setting, or with
// a plaintext transport still enabled, stops startup. File contents are
// checked when the node loads them (app.loadSecurity), before any listener.
func (c Config) validateSecurity(listenOK func(string) bool, listenHint string) error {
	switch c.SecurityMode {
	case "", SecurityOff:
		if c.RevocationFile != "" {
			return fmt.Errorf("revoked needs SECURITY_MODE=required: there are no certificates to revoke")
		}
		if c.PeerHTTP != "" || c.PeerHTTPAdvertise != "" {
			return fmt.Errorf("peer-http needs SECURITY_MODE=required: the peer listener exists only with mutual TLS")
		}
		return nil
	case SecurityRequired:
	default:
		return fmt.Errorf("invalid security-mode %q: use %s or %s", c.SecurityMode, SecurityOff, SecurityRequired)
	}
	missing := []string{}
	for _, f := range []struct{ env, v string }{
		{"TLS_CERT_FILE", c.TLSCertFile}, {"TLS_KEY_FILE", c.TLSKeyFile}, {"CA_FILE", c.CAFile},
		{"JWT_ISSUER", c.JWTIssuer}, {"JWT_AUDIENCE", c.JWTAudience},
	} {
		if strings.TrimSpace(f.v) == "" {
			missing = append(missing, f.env)
		}
	}
	hs, es := strings.TrimSpace(c.JWTKeyFile) != "", strings.TrimSpace(c.JWTPublicKeyFile) != ""
	if !hs && !es {
		missing = append(missing, "JWT_KEY_FILE (or JWT_PUBLIC_KEY_FILE)")
	}
	if len(missing) > 0 {
		return fmt.Errorf("SECURITY_MODE=required but %s not set", strings.Join(missing, ", "))
	}
	if hs && es {
		return fmt.Errorf("set only one of JWT_KEY_FILE (HS256) and JWT_PUBLIC_KEY_FILE (ES256)")
	}
	// The CW1 TCP/UDP transports are plaintext and unauthenticated. They are
	// regression-only (SECURITY_MODE=off); in secure mode events travel over
	// the mTLS peer listener instead.
	if c.TCP != "" || c.UDP != "" {
		return fmt.Errorf("SECURITY_MODE=required forbids the plaintext TCP/UDP transports (unset TCP_ADDR/UDP_ADDR)")
	}
	if len(c.EventPeers) > 0 && c.PeerHTTP == "" {
		return fmt.Errorf("event peers in secure mode are delivered over PEER_HTTP_ADDR, which is not set")
	}
	if c.PeerHTTP != "" && !listenOK(c.PeerHTTP) {
		return fmt.Errorf("invalid peer-http address %q: need %s", c.PeerHTTP, listenHint)
	}
	for _, u := range []struct{ name, v string }{{"http-advertise", c.HTTPAdvertise}, {"peer-http-advertise", c.PeerHTTPAdvertise}} {
		if u.v == "" {
			continue
		}
		if err := validAdvertiseURL(u.v); err != nil || !strings.HasPrefix(u.v, "https://") {
			return fmt.Errorf("invalid %s %q: secure mode needs https://host:port", u.name, u.v)
		}
	}
	if c.mode() == ModeContainer && c.PeerHTTP != "" && c.PeerHTTPAdvertise == "" {
		return fmt.Errorf("container mode with PEER_HTTP_ADDR requires PEER_HTTP_ADVERTISE")
	}
	return nil
}

func validAdvertiseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("need http(s)://host:port")
	}
	if !ValidPeerAddress(u.Host) {
		return fmt.Errorf("host must be a service name or loopback with a port, never 0.0.0.0")
	}
	return nil
}

// ValidSeed accepts a gRPC seed "host:port" (Week 8) or a peer HTTPS URL
// "https://host:port" (Week 10 secure gossip). Seeds are only candidates.
func ValidSeed(s string) error {
	if strings.HasPrefix(s, "https://") {
		return validAdvertiseURL(s)
	}
	if !ValidPeerAddress(s) {
		return fmt.Errorf("need host:port (service name or loopback) or https://host:port")
	}
	return nil
}

// SplitList splits a comma-separated list, trimming spaces and dropping empties.
func SplitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// EffectiveMaxFileBytes applies the default when MaxFileBytes is unset.
func (c Config) EffectiveMaxFileBytes() int64 {
	if c.MaxFileBytes == 0 {
		return DefaultMaxFileBytes
	}
	return c.MaxFileBytes
}

// validateSync bounds the Week 10 loops. Zero values mean "default" so that
// configurations built in code (tests) need not set them.
func (c Config) validateSync() error {
	if len(c.AllowedPeers) > 128 {
		return fmt.Errorf("too many allowed peers: at most 128")
	}
	for _, id := range c.AllowedPeers {
		if !ValidID(id) {
			return fmt.Errorf("invalid allowed peer %q", id)
		}
	}
	g, ttl, si, w := c.SyncTiming()
	if g < 50*time.Millisecond || g > 10*time.Second {
		return fmt.Errorf("invalid gossip-interval %v: 50ms..10s", g)
	}
	if ttl < 2*g || ttl > time.Minute {
		return fmt.Errorf("invalid peer-ttl %v: at least 2 x gossip-interval and at most 1m", ttl)
	}
	if si < 100*time.Millisecond || si > 5*time.Minute {
		return fmt.Errorf("invalid sync-interval %v: 100ms..5m", si)
	}
	if w < 1 || w > 8 {
		return fmt.Errorf("invalid sync-workers %d: 1..8", w)
	}
	return nil
}

// SyncTiming returns the Week 10 settings with defaults applied.
func (c Config) SyncTiming() (gossip, ttl, sync time.Duration, workers int) {
	gossip, ttl, sync, workers = c.GossipInterval, c.PeerTTL, c.SyncInterval, c.SyncWorkers
	if gossip == 0 {
		gossip = time.Second
	}
	if ttl == 0 {
		ttl = 4 * gossip
	}
	if sync == 0 {
		sync = 5 * time.Second
	}
	if workers == 0 {
		workers = 2
	}
	return
}

// PeerAllowed applies the enrolled-identity allow-list (empty list: any valid
// identity the lab CA issued).
func (c Config) PeerAllowed(id string) bool {
	if !ValidID(id) {
		return false
	}
	if len(c.AllowedPeers) == 0 {
		return true
	}
	for _, a := range c.AllowedPeers {
		if a == id {
			return true
		}
	}
	return false
}
