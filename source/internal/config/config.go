package config

import (
	"flag"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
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
}

// DefaultMaxFileBytes bounds one stored file (8 MiB).
const DefaultMaxFileBytes = 8 << 20

// Parse is provided infrastructure; students implement Validate.
func Parse(args []string, out io.Writer) (Config, error) {
	var c Config
	f := flag.NewFlagSet("node", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&c.ID, "id", "node-a", "unique local node ID")
	f.StringVar(&c.HTTP, "http", "127.0.0.1:8081", "HTTP listen address")
	f.StringVar(&c.TCP, "tcp", "", "Week 4: TCP address; empty disables")
	f.StringVar(&c.UDP, "udp", "", "Week 4: UDP address; empty disables")
	f.StringVar(&c.GRPC, "grpc", "", "Week 5: gRPC address; empty disables")
	f.StringVar(&c.Seed, "seed", "", "Week 3 metadata-only seed; replaced in Week 7 by -import-dir")
	f.StringVar(&c.DataDir, "data-dir", "", "Week 7: node-owned data directory (empty = ephemeral temp dir)")
	f.Int64Var(&c.MaxFileBytes, "max-file-bytes", DefaultMaxFileBytes, "Week 7: maximum size of one stored file")
	f.StringVar(&c.ImportDir, "import-dir", "", "Week 7: import regular files from this directory at startup (verified)")
	f.DurationVar(&c.Timeout, "timeout", 2*time.Second, "network operation timeout")
	eventPeers := f.String("event-peers", "", "Week 6: comma-separated peer TCP addresses for event notifications")
	if err := f.Parse(args); err != nil {
		return c, err
	}
	c.EventPeers = SplitList(*eventPeers)
	if len(f.Args()) != 0 {
		return c, fmt.Errorf("unexpected arguments: %v", f.Args())
	}
	return c, c.Validate()
}

// ValidID and ValidAddress are small supplied helpers, also reused by later models.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func ValidID(s string) bool { return idPattern.MatchString(s) }
func ValidAddress(s string) bool {
	h, p, e := net.SplitHostPort(s)
	if e != nil || h == "" {
		return false
	}
	n, e := strconv.Atoi(p)
	if e != nil || n < 1 || n > 65535 {
		return false
	}
	// Restrict this teaching scaffold to loopback. This is not authentication.
	return h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback())
}

func (c Config) Validate() error {
	if !ValidID(c.ID) {
		return fmt.Errorf("invalid id %q: use 1-32 letters, digits, '_' or '-'", c.ID)
	}
	if !ValidAddress(c.HTTP) {
		return fmt.Errorf("invalid http address %q: need a loopback host:port such as 127.0.0.1:8081", c.HTTP)
	}
	if c.Timeout <= 0 || c.Timeout > 30*time.Second {
		return fmt.Errorf("invalid timeout %v: must be greater than 0 and at most 30s", c.Timeout)
	}
	optional := []struct{ name, value string }{
		{"tcp", c.TCP}, {"udp", c.UDP}, {"grpc", c.GRPC},
	}
	for _, o := range optional {
		if o.value != "" && !ValidAddress(o.value) {
			return fmt.Errorf("invalid %s address %q: leave empty or use a loopback host:port", o.name, o.value)
		}
	}
	if c.Seed != "" {
		return fmt.Errorf("-seed (metadata without content) was replaced in Week 7 by -import-dir")
	}
	// 0 means "use DefaultMaxFileBytes" (see EffectiveMaxFileBytes).
	if c.MaxFileBytes < 0 || c.MaxFileBytes > 1<<30 {
		return fmt.Errorf("invalid max-file-bytes %d: 1..1073741824", c.MaxFileBytes)
	}
	if len(c.EventPeers) > 8 {
		return fmt.Errorf("too many event peers: at most 8")
	}
	for _, p := range c.EventPeers {
		if !ValidAddress(p) {
			return fmt.Errorf("invalid event peer %q: use a loopback host:port", p)
		}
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
