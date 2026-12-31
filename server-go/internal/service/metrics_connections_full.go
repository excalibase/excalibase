package service

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// FullLook is what a database said when it was asked for its connections, also when it had none left to
// answer with. SignedIn are logins; Unsigned are connections that have not got past the login, and Waiting
// names them (a process or a connection number).
type FullLook struct {
	SignedIn, Unsigned, Max int
	Refused                 bool
	Waiting                 []string
	// Unsure is a full database that the first look found mostly unsigned and the second did not confirm.
	Unsure bool
}

// strangers says who holds a full database: more connections that never signed in than all the others. An
// application's own pool is signed in, however hard it tries again (EXC-1471).
func (l FullLook) strangers() bool { return l.Unsigned > l.SignedIn }

func (l FullLook) share() float64 {
	if l.Refused {
		return fullDatabaseReadsAs
	}
	return float64((l.SignedIn+l.Unsigned)*100) / float64(l.Max)
}

// StillUnsignedAfter is long enough for a login from far away to get through, and shorter than the time a
// server waits for a connection that says nothing.
const StillUnsignedAfter = 3 * time.Second

// ConfirmStrangers looks again at a full database whose places are mostly unsigned. A login from far away is
// unsigned too, but only while it is on its way. So a connection counts as unsigned only when it is still the
// same, unsigned one a moment later. A server drops silent connections after a while, and a whole wave of them
// can be replaced between two looks, so one more pair is compared before the answer is "unsure". When a look
// cannot be had, nothing is confirmed: the database is told as full, and nobody is called a stranger on a guess.
func ConfirmStrangers(ctx context.Context, first FullLook, after time.Duration, again func() (FullLook, error)) FullLook {
	if first.share() < connectionsRaiseAt || !first.strangers() {
		return first
	}
	all := first.SignedIn + first.Unsigned
	waiting, stayed := first.Waiting, 0
	for pair := 0; pair < confirmPairs && stayed*2 <= all; pair++ {
		next, err := lookLater(ctx, after, again)
		if err != nil {
			log.Printf("the second look at a full database: %v", err)
			break
		}
		stayed = max(stayed, countIn(waiting, next.Waiting))
		waiting = next.Waiting
	}
	first.Unsigned, first.SignedIn = stayed, all-stayed
	first.Unsure = !first.strangers()
	return first
}

const confirmPairs = 2

// lookLater waits, unless the sample ends first, and looks.
func lookLater(ctx context.Context, after time.Duration, again func() (FullLook, error)) (FullLook, error) {
	select {
	case <-ctx.Done():
	case <-time.After(after):
	}
	if err := ctx.Err(); err != nil {
		return FullLook{}, err
	}
	return again()
}

// countIn is how many of the first are also in the second.
func countIn(first, second []string) int {
	there := make(map[string]bool, len(second))
	for _, id := range second {
		there[id] = true
	}
	n := 0
	for _, id := range first {
		if there[id] {
			n++
		}
	}
	return n
}

const (
	lookAnswered = "answered"
	lookRefused  = "refused"
	// fullDatabaseReadsAs is the share of a database that refuses every new login.
	fullDatabaseReadsAs = 100
	connectionsLogForm  = "metrics of %s: connections of %s: %v"
)

// postgresLookScript signs in as the superuser, for whom Postgres keeps places free. When even that is refused
// it reads the titles of the server's own processes, which needs no connection: a login's title ends in what
// it does, one that never signed in still carries the server's own title or says "authentication".
const postgresLookScript = `if out=$(PGOPTIONS='` + superuserSessionOptions + `' PGCONNECT_TIMEOUT=5 psql "$conn" -U postgres -XAt -F ' ' -c "$look_sql" 2>&1); then echo "$out"; exit 0; fi
case "$out" in *"too many clients already"*) ;; *) printf '%s\n' "$out" >&2; exit 1 ;; esac
echo ` + lookRefused + `
for f in /proc/[0-9]*/cmdline; do p=${f#/proc/}; printf '%s %s\n' "${p%/cmdline}" "$(tr '\000\n' '  ' <"$f")"; done 2>/dev/null
exit 0`

const postgresLookSQL = `SELECT '` + lookAnswered + `', pg_catalog.count(*), pg_catalog.current_setting('max_connections') FROM pg_catalog.pg_stat_activity WHERE backend_type OPERATOR(pg_catalog.=) 'client backend' AND pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid()`

var errConnectionsAnswer = errors.New("unexpected answer about the connections")

// scriptWith puts values into a script as shell variables: a single host's engine proxy takes a shell only as
// `sh -c <script>`, with nothing after it.
func scriptWith(script string, namesAndValues ...string) []string {
	var set strings.Builder
	for i := 0; i+1 < len(namesAndValues); i += 2 {
		set.WriteString(namesAndValues[i] + "='" + strings.ReplaceAll(namesAndValues[i+1], "'", `'\''`) + "'\n")
	}
	return []string{"sh", "-c", set.String() + script}
}

// PostgresLookCommand is the look, for every place that can run a command beside a Postgres.
func PostgresLookCommand() []string {
	return scriptWith(postgresLookScript, "conn", superuserConninfo(defaultPostgresSuperuser, 0), "look_sql", postgresLookSQL)
}

// ParsePostgresLook reads what the look printed.
func ParsePostgresLook(out string) (FullLook, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	first := strings.Fields(lines[0])
	if len(first) == 3 && first[0] == lookAnswered {
		signedIn, err := strconv.Atoi(first[1])
		most, errMax := strconv.Atoi(first[2])
		if err == nil && errMax == nil && most > 0 {
			return FullLook{SignedIn: signedIn, Max: most}, nil
		}
	}
	if strings.TrimSpace(lines[0]) != lookRefused {
		return FullLook{}, errConnectionsAnswer
	}
	return countTitles(lines[1:]), nil
}

// countTitles reads who holds a refusing server's places from the titles of its processes, each behind its
// process number.
func countTitles(lines []string) FullLook {
	look := FullLook{Refused: true}
	var servers []string
	for _, line := range lines {
		pid, title, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch title = strings.TrimSpace(title); {
		case strings.HasPrefix(title, "postgres: "):
			if !strings.Contains(title, ") ") && !strings.Contains(title, "[local] ") {
				continue // one of the server's own workers
			}
			if strings.HasSuffix(title, " authentication") || strings.HasSuffix(title, " startup") || strings.HasSuffix(title, " initializing") {
				look.Waiting = append(look.Waiting, pid)
			} else {
				look.SignedIn++
			}
		case isPostgresServer(title):
			servers = append(servers, pid)
		}
	}
	// The oldest of them is the server itself; the rest are connections that have not said who they are.
	if len(servers) > 0 {
		slices.SortFunc(servers, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b)) })
		look.Waiting = append(look.Waiting, servers[1:]...)
	}
	look.Unsigned = len(look.Waiting)
	return look
}

func isPostgresServer(title string) bool {
	program, _, _ := strings.Cut(title, " ")
	return strings.HasSuffix("/"+program, "/postgres")
}

// mysqlLookScript asks over the socket, and on the admin port when every ordinary place is taken: mysqld
// answers there however full it is, on the pod's own name only.
const mysqlLookScript = `ask() { mysql --defaults-extra-file="$defaults" --connect-timeout=5 "$@" --batch --skip-column-names -e "$look_sql"; }
ask 2>/dev/null || ask --protocol=tcp -h "$(uname -n)" -P33062`

// The counts first, then the number of each connection that has not signed in.
const mysqlLookSQL = `SELECT COUNT(*), COALESCE(SUM(user = 'unauthenticated user'), 0), @@GLOBAL.max_connections FROM performance_schema.processlist WHERE command <> 'Daemon' AND user <> 'system user' AND id <> CONNECTION_ID();
SELECT id FROM performance_schema.processlist WHERE user = 'unauthenticated user'`

func mysqlLookCommand() []string {
	return scriptWith(mysqlLookScript, "defaults", provisioner.MOCOAdminDefaultsFile, "look_sql", mysqlLookSQL)
}

func parseMySQLLook(out string) (FullLook, error) {
	counts, waiting, _ := strings.Cut(strings.TrimSpace(out), "\n")
	fields := strings.Fields(counts)
	if len(fields) != 3 {
		return FullLook{}, errConnectionsAnswer
	}
	var values [3]int
	for i, field := range fields {
		value, err := strconv.Atoi(field)
		if err != nil {
			return FullLook{}, errConnectionsAnswer
		}
		values[i] = value
	}
	if values[2] <= 0 {
		return FullLook{}, errConnectionsAnswer
	}
	return FullLook{SignedIn: values[0] - values[1], Unsigned: values[1], Max: values[2], Waiting: strings.Fields(waiting)}, nil
}

// noteLook puts one server's answer into the figures. The busiest server decides, and one filled by strangers
// is told as that whichever server it is.
func noteLook(metrics *domain.DatabaseMetrics, look FullLook) {
	percent := look.share()
	noteShare(metrics, percent)
	if percent >= connectionsRaiseAt && look.strangers() {
		metrics.ConnectionsHeldUnsigned = true
	}
	if look.Unsure {
		metrics.ConnectionsUnsure = true
	}
}

// lookAtPostgres asks one Postgres server that gave the exporter no figure why it did not. A server that is
// starting, stopped or slow says something else than "full", and is left without a figure as before.
func (s *MetricsService) lookAtPostgres(ctx context.Context, inst *domain.DatabaseInstance, pod string, metrics *domain.DatabaseMetrics) {
	s.noteServer(ctx, inst, pod, metrics, func() (FullLook, error) {
		out, err := s.k8sClient.ExecInPod(ctx, inst.Namespace, pod, postgresContainer, PostgresLookCommand())
		if err != nil {
			return FullLook{}, err
		}
		return ParsePostgresLook(out)
	})
}

// collectMySQLConnections asks every server of the project: the copies can be opened to the internet too.
func (s *MetricsService) collectMySQLConnections(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	for _, pod := range s.volumePods(ctx, inst, mysqlVolume(inst)) {
		s.noteServer(ctx, inst, pod, metrics, func() (FullLook, error) {
			out, err := s.k8sClient.ExecInPod(ctx, inst.Namespace, pod, mysqlContainer, mysqlLookCommand())
			if err != nil {
				return FullLook{}, err
			}
			return parseMySQLLook(out)
		})
	}
}

// noteServer looks at one server and puts its answer into the figures.
func (s *MetricsService) noteServer(ctx context.Context, inst *domain.DatabaseInstance, pod string, metrics *domain.DatabaseMetrics, ask func() (FullLook, error)) {
	look, err := ask()
	if err != nil {
		log.Printf(connectionsLogForm, inst.ProjectID, pod, err)
		return
	}
	// Once one server is told as filled by strangers, another cannot change that: no second wait.
	if !metrics.ConnectionsHeldUnsigned {
		look = ConfirmStrangers(ctx, look, s.stillUnsignedAfter, ask)
	}
	noteLook(metrics, look)
}

// OpenToAnyAddress says whether anybody on the internet can reach the project's database port.
type OpenToAnyAddress func(ctx context.Context, inst *domain.DatabaseInstance) (bool, error)

// SetOpenToAnyAddress lets the sampler tell a stranger from the project's own network.
func (s *MetricsService) SetOpenToAnyAddress(open OpenToAnyAddress) { s.openToAny = open }

// nameStrangers keeps "strangers" for a database strangers can reach. Behind a list or a closed port the same
// connections are the customer's own, and the database is only full. When the setting cannot be read, the
// reading is left out: a guess would frighten an honest customer or send them to the wrong remedy.
func (s *MetricsService) nameStrangers(ctx context.Context, inst *domain.DatabaseInstance, metrics *domain.DatabaseMetrics) {
	if !metrics.ConnectionsHeldUnsigned {
		return
	}
	if s.openToAny == nil {
		metrics.ConnectionsHeldUnsigned = false
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	defer cancel()
	open, err := s.openToAny(readCtx, inst)
	if err != nil {
		log.Printf("metrics of %s: who may reach the database: %v", inst.ProjectID, err)
		metrics.ConnectionsHeldUnsigned, metrics.ConnectionsUsedPercent = false, nil
		return
	}
	metrics.ConnectionsHeldUnsigned = open
}
