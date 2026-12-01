package attackview

import "fmt"

// signal is one fixed LogQL metric query and where its numbers land. The only
// thing a query takes from outside is the window, and that is an enum.
type signal struct {
	query string
	bump  func(*Source, int64)
}

// The labels every query groups by: where, who, and which database workload.
const (
	labelPostgresCluster = "cluster_pg"
	labelMySQLCluster    = "cluster_my"
	groupBy              = `sum by (namespace, src, ` + labelPostgresCluster + `, ` + labelMySQLCluster + `)`

	hubbleStream = `{job="hubble-flows", namespace=~".+-proj-.+"}`
	projectLogs  = `{namespace=~".+-proj-.+"}`
	// A flow's destination labels are Cilium's "k8s:cnpg.io/cluster=<name>" and
	// "k8s:app.kubernetes.io/instance=<name>" (MOCO); the names are [a-z0-9-].
	destinationCluster = ` | line_format "{{.dlabels}}"` +
		` | regexp "cnpg[.]io/cluster=(?P<` + labelPostgresCluster + `>[a-z0-9-]+)"` +
		` | regexp "app[.]kubernetes[.]io/instance=(?P<` + labelMySQLCluster + `>[a-z0-9-]+)"`
	flowFields      = ` | json src="flow.IP.source", verdict="flow.verdict", dlabels="flow.destination.labels"`
	droppedTemplate = groupBy + `(count_over_time(` + hubbleStream + flowFields + ` | verdict=~"DROPPED|ERROR"` + destinationCluster + ` [%s]))`
	synTemplate     = groupBy + `(count_over_time(` + hubbleStream + ` | json src="flow.IP.source", syn="flow.l4.TCP.flags.SYN", dlabels="flow.destination.labels" | syn="true"` + destinationCluster + ` [%s]))`
	// CNPG writes a JSON line whose record.connection_from is "host:port"; its
	// stream carries the cluster in cnpg_io_cluster.
	postgresTemplate = groupBy + `(count_over_time(` + projectLogs + ` |= "password authentication failed" | json conn="record.connection_from" | __error__="" | line_format "{{.conn}}" | regexp "^(?P<src>.+):[0-9]+$" | src!="" | label_format ` + labelPostgresCluster + `="{{.cnpg_io_cluster}}" [%s]))`
	// mysqld logs: Access denied for user 'name'@'host' (using password: YES);
	// MOCO's stream carries the cluster in app_kubernetes_io_instance.
	mysqlTemplate = groupBy + `(count_over_time(` + projectLogs + ` |= "Access denied for user" | regexp "@'(?P<src>[^']+)'" | src!="" | label_format ` + labelMySQLCluster + `="{{.app_kubernetes_io_instance}}" [%s]))`
)

func signals(window Window) []signal {
	span := string(window)
	return []signal{
		{fmt.Sprintf(droppedTemplate, span), func(src *Source, n int64) { src.DroppedFlows += n }},
		{fmt.Sprintf(synTemplate, span), func(src *Source, n int64) { src.SynFlows += n }},
		{fmt.Sprintf(postgresTemplate, span), addFailedLogin},
		{fmt.Sprintf(mysqlTemplate, span), addFailedLogin},
	}
}

func addFailedLogin(src *Source, n int64) { src.FailedLogins += n }
