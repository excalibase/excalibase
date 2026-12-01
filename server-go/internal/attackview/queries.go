package attackview

import "fmt"

// signal is one fixed LogQL metric query and where its numbers land. The only
// thing a query takes from outside is the window, and that is an enum.
type signal struct {
	query string
	add   func(counts, Sample)
}

const (
	hubbleStream    = `{job="hubble-flows", namespace=~".+-proj-.+"}`
	projectLogs     = `{namespace=~".+-proj-.+"}`
	droppedTemplate = `sum by (namespace, src) (count_over_time(` + hubbleStream + ` | json src="flow.IP.source", verdict="flow.verdict" | verdict=~"DROPPED|ERROR" [%s]))`
	synTemplate     = `sum by (namespace, src) (count_over_time(` + hubbleStream + ` | json src="flow.IP.source", syn="flow.l4.TCP.flags.SYN" | syn="true" [%s]))`
	// CNPG writes a JSON line whose record.connection_from is "host:port".
	postgresTemplate = `sum by (namespace, src) (count_over_time(` + projectLogs + ` |= "password authentication failed" | json conn="record.connection_from" | __error__="" | line_format "{{.conn}}" | regexp "^(?P<src>.+):[0-9]+$" | src!="" [%s]))`
	// mysqld logs: Access denied for user 'name'@'host' (using password: YES).
	mysqlTemplate = `sum by (namespace, src) (count_over_time(` + projectLogs + ` |= "Access denied for user" | regexp "@'(?P<src>[^']+)'" | src!="" [%s]))`
)

func signals(window Window) []signal {
	span := string(window)
	return []signal{
		{fmt.Sprintf(droppedTemplate, span), func(c counts, s Sample) {
			addSample(c, s, func(src *Source, n int64) { src.DroppedFlows += n })
		}},
		{fmt.Sprintf(synTemplate, span), func(c counts, s Sample) {
			addSample(c, s, func(src *Source, n int64) { src.SynFlows += n })
		}},
		{fmt.Sprintf(postgresTemplate, span), addFailedLogin},
		{fmt.Sprintf(mysqlTemplate, span), addFailedLogin},
	}
}

func addFailedLogin(c counts, s Sample) {
	addSample(c, s, func(src *Source, n int64) { src.FailedLogins += n })
}
