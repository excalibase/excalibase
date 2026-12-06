package domain

import (
	"regexp"
	"strings"
	"testing"
)

const (
	sshTestSuffix  = "db.example.test"
	sshTestProject = "proj-a3k9fx7b2k"
	sshTestOther   = "proj-zzzzzzzzz9"
)

func TestResolveSSHTarget_AcceptsOnlyTheNameStudioShowsOrTheBareID(t *testing.T) {
	cases := map[string]struct {
		host string
		port int
	}{
		"the full name":          {sshTestProject + "." + sshTestSuffix, 5432},
		"the bare id":            {sshTestProject, 5432},
		"mysql port":             {sshTestProject + "." + sshTestSuffix, 3306},
		"documentdb port":        {sshTestProject, 10260},
		"upper case is folded":   {"PROJ-A3K9FX7B2K.DB.Example.TEST", 5432},
		"upper case bare id":     {"Proj-A3K9fx7b2K", 3306},
		"another project's name": {sshTestOther + "." + sshTestSuffix, 5432},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := ResolveSSHTarget(tc.host, tc.port, sshTestSuffix)
			want := strings.ToLower(strings.SplitN(tc.host, ".", 2)[0])
			if !ok || got.ProjectID != want || got.Port != tc.port {
				t.Fatalf("got %+v, %v; want %s:%d", got, ok, want, tc.port)
			}
		})
	}
}

// The client's host is a selector, never an address: anything that is not
// exactly a project's name is refused, whatever it would resolve to.
var sshTargetCorpus = map[string]string{
	"empty":                        "",
	"ipv4 literal":                 "10.0.0.5",
	"ipv4 loopback":                "127.0.0.1",
	"metadata address":             "169.254.169.254",
	"ipv6 literal":                 "::1",
	"bracketed ipv6":               "[fd00::1]",
	"decimal ipv4":                 "2130706433",
	"hex ipv4":                     "0x7f000001",
	"localhost":                    "localhost",
	"a kubernetes service":         "kubernetes.default.svc",
	"the platform database":        "platform-db-rw.excalibase.svc.cluster.local",
	"an internal service name":     sshTestProject + "-postgres-rw." + sshTestProject + ".svc.cluster.local",
	"the suffix alone":             sshTestSuffix,
	"suffix under an evil domain":  sshTestProject + "." + sshTestSuffix + ".evil.com",
	"evil domain before suffix":    sshTestProject + ".evil.com." + sshTestSuffix,
	"another suffix":               sshTestProject + ".db.example.org",
	"suffix without the dot":       sshTestProject + sshTestSuffix,
	"trailing dot":                 sshTestProject + "." + sshTestSuffix + ".",
	"trailing dot on the bare id":  sshTestProject + ".",
	"leading dot":                  "." + sshTestProject,
	"double dot":                   sshTestProject + ".." + sshTestSuffix,
	"a label in front":             "x." + sshTestProject + "." + sshTestSuffix,
	"id too short":                 "proj-a3k9fx7b2",
	"id too long":                  "proj-a3k9fx7b2k1",
	"id with a dash":               "proj-a3k9-x7b2k",
	"id with an underscore":        "proj-a3k9_x7b2k",
	"a container id":               "prj-abcdefghijkl",
	"a public alias":               "db-a3k9fx7b2k",
	"no prefix":                    "a3k9fx7b2k",
	"the reserved ssh name":        "ssh." + sshTestSuffix,
	"nul inside":                   "proj-a3k9fx7b2k\x00." + sshTestSuffix,
	"nul after":                    sshTestProject + "\x00",
	"newline after":                sshTestProject + "\n",
	"space after":                  sshTestProject + " ",
	"tab inside":                   "proj-a3k9\tx7b2k",
	"percent-escaped dot":          sshTestProject + "%2e" + sshTestSuffix,
	"percent-escaped id":           "proj%2da3k9fx7b2k",
	"a port in the host":           sshTestProject + ":5432",
	"a user in the host":           "root@" + sshTestProject,
	"a path":                       sshTestProject + "/../x",
	"idn kelvin sign folds to k":   "proj-a3K9fx7b2k",
	"idn fullwidth letters":        "ｐｒｏｊ-a3k9fx7b2k",
	"idn dotless i":                "proj-a3k9fx7b2ı",
	"idn ideographic full stop":    sshTestProject + "。" + sshTestSuffix,
	"punycode":                     "xn--proj-a3k9fx7b2k",
	"invalid utf-8":                "proj-a3k9fx7b2\xff",
	"over 255 bytes":               sshTestProject + "." + strings.Repeat("a", 250),
	"five thousand bytes":          strings.Repeat("a", 5000),
	"five thousand bytes of an id": strings.Repeat(sshTestProject, 500),
}

func TestResolveSSHTarget_RefusesTheSSRFCorpus(t *testing.T) {
	for name, host := range sshTargetCorpus {
		for _, port := range []int{5432, 3306, 10260} {
			if got, ok := ResolveSSHTarget(host, port, sshTestSuffix); ok || got != (SSHTargetSelector{}) {
				t.Errorf("%s (%q:%d) resolved to %+v", name, host, port, got)
			}
		}
	}
}

func TestResolveSSHTarget_RefusesEveryPortButTheThreeCanonicalOnes(t *testing.T) {
	for _, port := range []int{-1, 0, 1, 22, 80, 443, 2222, 5431, 5433, 3307, 6443, 8080, 10250, 10259, 10261, 27017, 30432, 65535, 65536, 70000} {
		if got, ok := ResolveSSHTarget(sshTestProject, port, sshTestSuffix); ok {
			t.Errorf("port %d resolved to %+v", port, got)
		}
	}
}

// With no suffix configured only the bare id can match; a name is never
// compared against an empty or dot-only suffix.
func TestResolveSSHTarget_AnEmptySuffixMatchesOnlyTheBareID(t *testing.T) {
	for _, suffix := range []string{"", ".", " "} {
		if _, ok := ResolveSSHTarget(sshTestProject, 5432, suffix); !ok {
			t.Errorf("suffix %q: the bare id was refused", suffix)
		}
		for _, host := range []string{sshTestProject + ".", sshTestProject + "." + suffix, sshTestProject + ".anything"} {
			if _, ok := ResolveSSHTarget(host, 5432, suffix); ok {
				t.Errorf("suffix %q: %q resolved", suffix, host)
			}
		}
	}
	if _, ok := ResolveSSHTarget(sshTestProject+".DB.Example.Test", 5432, "Db.EXAMPLE.test"); !ok {
		t.Error("the suffix is compared without regard to case")
	}
}

// The length bound holds whatever the suffix is: a name over 255 bytes is not
// a DNS name, even when it is exactly the id under a (misconfigured) long suffix.
func TestResolveSSHTarget_RefusesAnOverLongNameEvenUnderAMatchingSuffix(t *testing.T) {
	longSuffix := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "." + strings.Repeat("d", 60)
	if _, ok := ResolveSSHTarget(sshTestProject+"."+longSuffix, 5432, longSuffix); ok {
		t.Fatalf("a %d-byte name resolved", len(sshTestProject)+1+len(longSuffix))
	}
	shorter := longSuffix[:200]
	if _, ok := ResolveSSHTarget(sshTestProject+"."+shorter, 5432, shorter); !ok {
		t.Fatal("a name within the bound was refused")
	}
}

var sshProjectIDShape = regexp.MustCompile(`^proj-[a-z0-9]{10}$`)

func FuzzResolveSSHTarget(f *testing.F) {
	for _, host := range sshTargetCorpus {
		f.Add(host, 5432)
	}
	f.Add(sshTestProject+"."+sshTestSuffix, 5432)
	f.Add(sshTestProject, 3306)
	f.Add("PROJ-A3K9FX7B2K", 10260)
	f.Fuzz(func(t *testing.T, host string, port int) {
		got, ok := ResolveSSHTarget(host, port, sshTestSuffix)
		if !ok {
			if got != (SSHTargetSelector{}) {
				t.Fatalf("a refusal carried %+v", got)
			}
			return
		}
		if !sshProjectIDShape.MatchString(got.ProjectID) || !IsSSHForwardPort(got.Port) || got.Port != port {
			t.Fatalf("%q:%d resolved to %+v", host, port, got)
		}
		lowered := strings.ToLower(host)
		if lowered != got.ProjectID && lowered != got.ProjectID+"."+sshTestSuffix {
			t.Fatalf("%q resolved to %s without being its name", host, got.ProjectID)
		}
		if len(host) > 255 {
			t.Fatalf("a %d-byte host resolved", len(host))
		}
	})
}

func sshInstance(dbType DatabaseType, documentDB, noDatabase bool) *DatabaseInstance {
	return &DatabaseInstance{ProjectID: sshTestProject, DBType: dbType, DocumentDB: documentDB, NoDatabase: noDatabase,
		Namespace: "ns-" + sshTestProject, Infra: NewInfraNames(sshTestProject)}
}

// (engine, port) -> Service is an explicit table. The address is built only
// from the stored names, on the canonical port, never the public one.
func TestSSHForwardFor_EngineAndPortTable(t *testing.T) {
	ns := "ns-" + sshTestProject
	cases := map[string]struct {
		inst *DatabaseInstance
		port int
		want SSHForward
	}{
		"postgres 5432":      {sshInstance(PostgreSQL, false, false), 5432, SSHForward{Engine: SSHEnginePostgres, Host: sshTestProject + "-postgres-rw." + ns + ".svc.cluster.local", Port: 5432}},
		"documentdb 5432":    {sshInstance(PostgreSQL, true, false), 5432, SSHForward{Engine: SSHEnginePostgres, Host: sshTestProject + "-postgres-rw." + ns + ".svc.cluster.local", Port: 5432}},
		"documentdb 10260":   {sshInstance(PostgreSQL, true, false), 10260, SSHForward{Engine: SSHEngineDocumentDB, Host: sshTestProject + "-documentdb." + ns + ".svc.cluster.local", Port: 10260}},
		"mysql 3306":         {sshInstance(MySQL, false, false), 3306, SSHForward{Engine: SSHEngineMySQL, Host: "moco-" + sshTestProject + "-mysql-primary." + ns + ".svc.cluster.local", Port: 3306}},
		"postgres 3306":      {sshInstance(PostgreSQL, false, false), 3306, SSHForward{}},
		"postgres 10260":     {sshInstance(PostgreSQL, false, false), 10260, SSHForward{}},
		"documentdb 3306":    {sshInstance(PostgreSQL, true, false), 3306, SSHForward{}},
		"mysql 5432":         {sshInstance(MySQL, false, false), 5432, SSHForward{}},
		"mysql 10260":        {sshInstance(MySQL, false, false), 10260, SSHForward{}},
		"no database 5432":   {sshInstance(PostgreSQL, false, true), 5432, SSHForward{}},
		"no database 3306":   {sshInstance(MySQL, false, true), 3306, SSHForward{}},
		"no database 10260":  {sshInstance(PostgreSQL, true, true), 10260, SSHForward{}},
		"unknown engine":     {sshInstance(DatabaseType("ORACLE"), false, false), 5432, SSHForward{}},
		"empty engine":       {sshInstance(DatabaseType(""), false, false), 5432, SSHForward{}},
		"postgres on 22":     {sshInstance(PostgreSQL, false, false), 22, SSHForward{}},
		"postgres on public": {sshInstance(PostgreSQL, false, false), 30432, SSHForward{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := SSHForwardFor(tc.inst, tc.port)
			if got != tc.want || ok != (tc.want != SSHForward{}) {
				t.Fatalf("got %+v, %v; want %+v", got, ok, tc.want)
			}
		})
	}
}

// A project whose stored names or namespace are missing or malformed gets no
// forward: nothing is derived from the id in their place.
func TestSSHForwardFor_RefusesWithoutUsableStoredNames(t *testing.T) {
	broken := map[string]func(*DatabaseInstance){
		"nil instance":              nil,
		"no namespace":              func(i *DatabaseInstance) { i.Namespace = "" },
		"namespace with a dot":      func(i *DatabaseInstance) { i.Namespace = "kube-system.svc" },
		"namespace with a slash":    func(i *DatabaseInstance) { i.Namespace = "a/b" },
		"namespace in upper case":   func(i *DatabaseInstance) { i.Namespace = "NS" },
		"no cluster name":           func(i *DatabaseInstance) { i.Infra.ClusterName = "" },
		"cluster name with a dot":   func(i *DatabaseInstance) { i.Infra.ClusterName = "x.kube-system" },
		"cluster name with a colon": func(i *DatabaseInstance) { i.Infra.ClusterName = "x:5432" },
		"no infra names at all":     func(i *DatabaseInstance) { i.Infra = InfraNames{} },
	}
	for name, change := range broken {
		var inst *DatabaseInstance
		if change != nil {
			inst = sshInstance(PostgreSQL, false, false)
			change(inst)
		}
		if got, ok := SSHForwardFor(inst, 5432); ok || got != (SSHForward{}) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// A stored cluster name that differs from the project id (EXC-947) is used as stored.
func TestSSHForwardFor_UsesTheStoredClusterNameNotTheID(t *testing.T) {
	inst := sshInstance(PostgreSQL, false, false)
	inst.Infra = NewInfraNames("proj-oldkey0001")
	got, ok := SSHForwardFor(inst, 5432)
	if !ok || got.Host != "proj-oldkey0001-postgres-rw.ns-"+sshTestProject+".svc.cluster.local" {
		t.Fatalf("got %+v, %v", got, ok)
	}
}

func TestSSHForwardPortsAreTheThreeCanonicalOnes(t *testing.T) {
	for port := 0; port <= 65535; port++ {
		if want := port == 5432 || port == 3306 || port == 10260; IsSSHForwardPort(port) != want {
			t.Fatalf("port %d: %v", port, IsSSHForwardPort(port))
		}
	}
}

func TestSSHDenyReasonsAreTheSixCodes(t *testing.T) {
	want := []SSHDenyReason{"no_such_target", "forbidden", "switch_off", "banned", "project_not_running", "unavailable"}
	got := []SSHDenyReason{SSHDenyNoSuchTarget, SSHDenyForbidden, SSHDenySwitchOff, SSHDenyBanned, SSHDenyProjectNotRunning, SSHDenyUnavailable}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("code %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestDBSourceAllowList_AdmitsAddress(t *testing.T) {
	listed := DBSourceAllowList{Access: DBSourceAccessListed, Sources: []string{"203.0.113.0/24", "2001:db8:1::/48", "198.51.100.7/32"}}
	cases := map[string]struct {
		list DBSourceAllowList
		ip   string
		want bool
	}{
		"unset admits any":          {DBSourceAllowList{}, "192.0.2.1", true},
		"any admits any":            {DBSourceAllowList{Access: DBSourceAccessAny}, "192.0.2.1", true},
		"any admits even garbage":   {DBSourceAllowList{Access: DBSourceAccessAny}, "not-an-ip", true},
		"listed, inside":            {listed, "203.0.113.200", true},
		"listed, single address":    {listed, "198.51.100.7", true},
		"listed, ipv6 inside":       {listed, "2001:db8:1:2::9", true},
		"listed, mapped v4 inside":  {listed, "::ffff:203.0.113.9", true},
		"listed, outside":           {listed, "203.0.114.1", false},
		"listed, ipv6 outside":      {listed, "2001:db8:2::1", false},
		"listed, neighbour address": {listed, "198.51.100.8", false},
		"listed, no address":        {listed, "", false},
		"listed, garbage":           {listed, "203.0.113.5; drop", false},
		"listed, with a port":       {listed, "203.0.113.5:22", false},
		"listed, with a zone":       {listed, "fe80::1%eth0", false},
		"listed but empty":          {DBSourceAllowList{Access: DBSourceAccessListed}, "203.0.113.5", false},
		"listed, bad stored prefix": {DBSourceAllowList{Access: DBSourceAccessListed, Sources: []string{"not-a-prefix"}}, "203.0.113.5", false},
		"host-only database":        {DBSourceAllowList{Access: DBSourceAccessHost}, "127.0.0.1", false},
		"an unknown access value":   {DBSourceAllowList{Access: DBSourceAccess("everyone")}, "203.0.113.5", false},
	}
	for name, tc := range cases {
		if got := tc.list.AdmitsAddress(tc.ip); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
