package sshbastion

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

const (
	dialProject  = "proj-abcdefghij"
	dialOrg      = "org1"
	dialNS       = dialOrg + "-" + dialProject
	dialPGHost   = "proj-abcdefghij-postgres-rw." + dialNS + ".svc.cluster.local"
	dialServedIP = "10.43.0.10"
)

var testServiceCIDRs = []netip.Prefix{netip.MustParsePrefix("10.43.0.0/16"), netip.MustParsePrefix("fd00:10:96::/108")}

// fakeResolver answers every lookup with addrs (or err) and records the names.
type fakeResolver struct {
	mu    sync.Mutex
	addrs []netip.Addr
	err   error
	names []string
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, host)
	return r.addrs, r.err
}

func (r *fakeResolver) lookups() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

// recordingDial records each address it is asked for and returns a pipe.
type recordingDial struct {
	mu    sync.Mutex
	addrs []string
}

func (d *recordingDial) dial(_ context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addrs = append(d.addrs, network+" "+addr)
	near, far := net.Pipe()
	_ = far.Close()
	return near, nil
}

func (d *recordingDial) dialled() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

func newTestServiceDialer(t *testing.T, resolver *fakeResolver) (*ServiceDialer, *recordingDial) {
	t.Helper()
	d, err := NewServiceDialer(ServiceDialerConfig{ServiceCIDRs: testServiceCIDRs, Resolver: resolver})
	if err != nil {
		t.Fatalf("NewServiceDialer: %v", err)
	}
	rec := &recordingDial{}
	d.dial = rec.dial
	return d, rec
}

func dialGrant(engine, host string, port int) Grant {
	return Grant{Allow: true, SessionID: testSessionID, UserID: "user-1", ProjectID: dialProject,
		Engine: engine, InternalHost: host, InternalPort: port}
}

func servedAt(ip string) *fakeResolver {
	return &fakeResolver{addrs: []netip.Addr{netip.MustParseAddr(ip)}}
}

func TestServiceDialerDialsTheOneAddressItResolved(t *testing.T) {
	cases := map[string]struct {
		grant Grant
		want  string
	}{
		"postgres":         {dialGrant("postgres", dialPGHost, 5432), "tcp 10.43.0.10:5432"},
		"mysql":            {dialGrant("mysql", "moco-proj-abcdefghij-mysql-primary."+dialNS+".svc.cluster.local", 3306), "tcp 10.43.0.10:3306"},
		"documentdb":       {dialGrant("documentdb", "proj-abcdefghij-documentdb."+dialNS+".svc.cluster.local", 10260), "tcp 10.43.0.10:10260"},
		"renamed cluster":  {dialGrant("postgres", "legacy-key-postgres-rw."+dialNS+".svc.cluster.local", 5432), "tcp 10.43.0.10:5432"},
		"org with hyphens": {dialGrant("postgres", "proj-abcdefghij-postgres-rw.my-org-2-"+dialProject+".svc.cluster.local", 5432), "tcp 10.43.0.10:5432"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := servedAt(dialServedIP)
			d, rec := newTestServiceDialer(t, resolver)
			conn, err := d.Dial(context.Background(), tc.grant)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			_ = conn.Close()
			if got := rec.dialled(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("dialled %v, want [%s]", got, tc.want)
			}
			if got := resolver.lookups(); len(got) != 1 || got[0] != tc.grant.InternalHost+"." {
				t.Fatalf("looked up %v, want exactly the granted name once", got)
			}
		})
	}
}

func TestServiceDialerDialsAnIPv6ServiceAddress(t *testing.T) {
	d, rec := newTestServiceDialer(t, servedAt("fd00:10:96::a"))
	conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	_ = conn.Close()
	if got := rec.dialled(); len(got) != 1 || got[0] != "tcp [fd00:10:96::a]:5432" {
		t.Fatalf("dialled %v", got)
	}
}

// The SSRF corpus at the bastion: a grant whose address is not one database
// Service in the namespace of the project it names is refused before any
// lookup, so a wrong or tampered control-plane answer reaches nothing.
func TestServiceDialerRefusesAnAddressThatIsNotTheProjectsService(t *testing.T) {
	pg := func(host string) Grant { return dialGrant("postgres", host, 5432) }
	svc := func(name, ns string) string { return name + "." + ns + ".svc.cluster.local" }
	cases := map[string]Grant{
		"ip literal":               pg(dialServedIP),
		"ip literal with port":     pg(dialServedIP + ":5432"),
		"loopback name":            pg("localhost"),
		"metadata address":         pg("169.254.169.254"),
		"ipv6 literal":             pg("[::1]"),
		"kubernetes api":           pg("kubernetes.default.svc.cluster.local"),
		"short service name":       pg("proj-abcdefghij-postgres-rw." + dialNS + ".svc"),
		"other project namespace":  pg(svc("proj-abcdefghij-postgres-rw", dialOrg+"-proj-zzzzzzzzzz")),
		"namespace is the project": pg(svc("proj-abcdefghij-postgres-rw", dialProject)),
		"namespace with empty org": pg(svc("proj-abcdefghij-postgres-rw", "-"+dialProject)),
		"project id inside ns":     pg(svc("proj-abcdefghij-postgres-rw", dialNS+"-x")),
		"platform namespace":       pg(svc("excalibase-postgres-rw", "excalibase")),
		"extra label":              pg("a." + dialPGHost),
		"no cluster suffix":        pg("proj-abcdefghij-postgres-rw." + dialNS),
		"dotted namespace":         pg("proj-abcdefghij-postgres-rw.evil." + dialNS + ".svc.cluster.local"),
		"suffix then more":         pg(dialPGHost + ".evil.example"),
		"trailing dot":             pg(dialPGHost + "."),
		"uppercase":                pg(strings.ToUpper(dialPGHost)),
		"nul byte":                 pg("proj-abcdefghij-postgres-rw\x00." + dialNS + ".svc.cluster.local"),
		"percent escape":           pg("proj-abcdefghij-postgres-rw%2e" + dialNS + ".svc.cluster.local"),
		"unicode":                  pg("proj-abcdefghij-postgres-rw." + dialOrg + "-proj-abcdefghİj.svc.cluster.local"),
		"over long":                pg(strings.Repeat("a", 5000) + "-postgres-rw." + dialNS + ".svc.cluster.local"),
		"empty":                    pg(""),
		"replica service":          pg(svc("proj-abcdefghij-postgres-ro", dialNS)),
		"public service":           pg(svc("proj-abcdefghij-postgres-public", dialNS)),
		"mysql service on 5432":    pg(svc("moco-proj-abcdefghij-mysql-primary", dialNS)),
		"postgres on 3306":         dialGrant("postgres", dialPGHost, 3306),
		"postgres on ssh port":     dialGrant("postgres", dialPGHost, 22),
		"mysql service as pg":      dialGrant("mysql", dialPGHost, 3306),
		"documentdb on 5432":       dialGrant("documentdb", svc("proj-abcdefghij-documentdb", dialNS), 5432),
		"unknown engine":           dialGrant("redis", dialPGHost, 5432),
		"port zero":                dialGrant("postgres", dialPGHost, 0),
		"port out of range":        dialGrant("postgres", dialPGHost, 70000),
		"no project":               {Allow: true, Engine: "postgres", InternalHost: dialPGHost, InternalPort: 5432},
		"container id as project":  {Allow: true, ProjectID: "prj-abcdefghij", Engine: "postgres", InternalHost: svc("x-postgres-rw", dialOrg+"-prj-abcdefghij"), InternalPort: 5432},
		"not allowed":              {ProjectID: dialProject, Engine: "postgres", InternalHost: dialPGHost, InternalPort: 5432},
	}
	for name, grant := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := servedAt(dialServedIP)
			d, rec := newTestServiceDialer(t, resolver)
			if conn, err := d.Dial(context.Background(), grant); err == nil {
				_ = conn.Close()
				t.Fatalf("dialled %q", grant.InternalHost)
			}
			if len(resolver.lookups()) != 0 || len(rec.dialled()) != 0 {
				t.Fatalf("looked up %v, dialled %v", resolver.lookups(), rec.dialled())
			}
		})
	}
}

// The name resolved, the answer must be exactly one address inside the
// Service range; anything else is never dialled.
func TestServiceDialerRefusesAResolvedAddressOutsideTheServiceRange(t *testing.T) {
	addrs := func(ips ...string) *fakeResolver {
		r := &fakeResolver{}
		for _, ip := range ips {
			r.addrs = append(r.addrs, netip.MustParseAddr(ip))
		}
		return r
	}
	cases := map[string]*fakeResolver{
		"no address":         addrs(),
		"two addresses":      addrs(dialServedIP, "10.43.0.11"),
		"loopback":           addrs("127.0.0.1"),
		"metadata":           addrs("169.254.169.254"),
		"pod range":          addrs("10.42.0.7"),
		"public":             addrs("203.0.113.5"),
		"ipv6 loopback":      addrs("::1"),
		"unspecified":        addrs("0.0.0.0"),
		"v6 outside range":   addrs("fd00:10:97::1"),
		"lookup error":       {err: errors.New("no such host")},
		"in range then not":  addrs(dialServedIP, "127.0.0.1"),
		"not then in range":  addrs("169.254.169.254", dialServedIP),
		"mapped v4 loopback": addrs("::ffff:127.0.0.1"),
	}
	for name, resolver := range cases {
		t.Run(name, func(t *testing.T) {
			d, rec := newTestServiceDialer(t, resolver)
			if conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432)); err == nil {
				_ = conn.Close()
				t.Fatal("dialled")
			}
			if got := rec.dialled(); len(got) != 0 {
				t.Fatalf("dialled %v", got)
			}
		})
	}
}

func TestServiceDialerAcceptsTheSameAddressTwice(t *testing.T) {
	resolver := &fakeResolver{addrs: []netip.Addr{netip.MustParseAddr(dialServedIP), netip.MustParseAddr("::ffff:" + dialServedIP)}}
	d, rec := newTestServiceDialer(t, resolver)
	conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	_ = conn.Close()
	if got := rec.dialled(); len(got) != 1 || got[0] != "tcp 10.43.0.10:5432" {
		t.Fatalf("dialled %v", got)
	}
}

// The Service range is required and must look like one: private, and no
// wider than Kubernetes allows (/12 for IPv4, /108 for IPv6).
func TestNewServiceDialerRefusesAMissingOrImplausibleServiceRange(t *testing.T) {
	cases := map[string][]netip.Prefix{
		"none":                        nil,
		"public":                      {netip.MustParsePrefix("203.0.113.0/24")},
		"loopback":                    {netip.MustParsePrefix("127.0.0.0/16")},
		"link local":                  {netip.MustParsePrefix("169.254.0.0/16")},
		"too wide v4":                 {netip.MustParsePrefix("10.0.0.0/8")},
		"too wide v6":                 {netip.MustParsePrefix("fd00::/64")},
		"everything":                  {netip.MustParsePrefix("0.0.0.0/0")},
		"one good one bad":            {netip.MustParsePrefix("10.43.0.0/16"), netip.MustParsePrefix("0.0.0.0/0")},
		"invalid":                     {{}},
		"private start, public block": {netip.MustParsePrefix("192.168.0.0/12")},
		"private start, /13":          {netip.MustParsePrefix("192.168.0.0/13")},
		"public start, private end":   {netip.MustParsePrefix("172.0.0.0/11")},
	}
	for name, cidrs := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewServiceDialer(ServiceDialerConfig{ServiceCIDRs: cidrs, Resolver: servedAt(dialServedIP)}); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for _, good := range [][]netip.Prefix{{netip.MustParsePrefix("10.43.0.0/16")}, {netip.MustParsePrefix("10.96.0.0/12")}, testServiceCIDRs} {
		if _, err := NewServiceDialer(ServiceDialerConfig{ServiceCIDRs: good}); err != nil {
			t.Errorf("refused %v: %v", good, err)
		}
	}
}

func FuzzServiceDialerTarget(f *testing.F) {
	f.Add(dialProject, "postgres", dialPGHost, 5432)
	f.Add(dialProject, "postgres", "169.254.169.254", 80)
	f.Add(dialProject, "mysql", "moco-x-mysql-primary."+dialNS+".svc.cluster.local", 3306)
	f.Add("", "", "", 0)
	f.Fuzz(func(t *testing.T, project, engine, host string, port int) {
		target, ok := checkServiceTarget(Grant{Allow: true, ProjectID: project, Engine: engine, InternalHost: host, InternalPort: port})
		if !ok {
			return
		}
		if !strings.HasSuffix(target.host, "-"+project+".svc.cluster.local") || !projectIDShape.MatchString(project) {
			t.Fatalf("accepted %q for %q", host, project)
		}
		if port != 5432 && port != 3306 && port != 10260 {
			t.Fatalf("accepted port %d", port)
		}
		if _, err := netip.ParseAddr(host); err == nil {
			t.Fatalf("accepted an address literal %q", host)
		}
	})
}

// The name is looked up fully qualified, so no search domain applies.
func TestServiceDialerLooksTheNameUpFullyQualified(t *testing.T) {
	resolver := servedAt(dialServedIP)
	d, _ := newTestServiceDialer(t, resolver)
	conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	_ = conn.Close()
	if got := resolver.lookups(); len(got) != 1 || got[0] != dialPGHost+"." {
		t.Fatalf("looked up %v", got)
	}
}

// A dual-stack Service answers with both families: one family is picked,
// the family of the first configured range, and one address of it is dialled.
func TestServiceDialerPicksOneFamilyOnADualStackService(t *testing.T) {
	v4, v6 := netip.MustParseAddr(dialServedIP), netip.MustParseAddr("fd00:10:96::5")
	cases := map[string]struct {
		cidrs []netip.Prefix
		addrs []netip.Addr
		want  string
	}{
		"v4 range first":             {testServiceCIDRs, []netip.Addr{v4, v6}, "tcp 10.43.0.10:5432"},
		"v4 range first, aaaa first": {testServiceCIDRs, []netip.Addr{v6, v4}, "tcp 10.43.0.10:5432"},
		"v6 range first":             {[]netip.Prefix{testServiceCIDRs[1], testServiceCIDRs[0]}, []netip.Addr{v4, v6}, "tcp [fd00:10:96::5]:5432"},
		"only the other family":      {testServiceCIDRs, []netip.Addr{v6}, "tcp [fd00:10:96::5]:5432"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := &recordingDial{}
			d, err := NewServiceDialer(ServiceDialerConfig{ServiceCIDRs: tc.cidrs, Resolver: &fakeResolver{addrs: tc.addrs}})
			if err != nil {
				t.Fatal(err)
			}
			d.dial = rec.dial
			conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432))
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			_ = conn.Close()
			if got := rec.dialled(); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("dialled %v, want %s", got, tc.want)
			}
		})
	}
}

// The chosen family still needs exactly one address, inside the range.
func TestServiceDialerRefusesADualStackAnswerWhoseChosenFamilyIsBad(t *testing.T) {
	v6 := netip.MustParseAddr("fd00:10:96::5")
	cases := map[string][]netip.Addr{
		"two v4":            {netip.MustParseAddr(dialServedIP), netip.MustParseAddr("10.43.0.11"), v6},
		"v4 outside, v6 in": {netip.MustParseAddr("10.42.0.7"), v6},
	}
	for name, addrs := range cases {
		t.Run(name, func(t *testing.T) {
			d, rec := newTestServiceDialer(t, &fakeResolver{addrs: addrs})
			if conn, err := d.Dial(context.Background(), dialGrant("postgres", dialPGHost, 5432)); err == nil {
				_ = conn.Close()
				t.Fatal("dialled")
			}
			if got := rec.dialled(); len(got) != 0 {
				t.Fatalf("dialled %v", got)
			}
		})
	}
}
