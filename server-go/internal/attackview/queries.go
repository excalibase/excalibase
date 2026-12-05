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

	labelPort        = "port"
	labelDestination = "dst"
	// Drops at the public edge happen before DNAT, so their destination is the node
	// and the exporter labels them namespace "_none"; only the public port names the database.
	publicDropTemplate = `sum by (src, ` + labelPort + `, ` + labelDestination + `) (count_over_time({job="hubble-flows", namespace="_none"}` +
		` | json src="flow.IP.source", ` + labelDestination + `="flow.IP.destination", verdict="flow.verdict", ` + labelPort + `="flow.l4.TCP.destination_port"` +
		` | verdict=~"DROPPED|ERROR" | ` + labelPort + `!="" [%s]))`

	hubbleStream = `{job="hubble-flows", namespace=~".+-proj-.+"}`
	projectLogs  = `{namespace=~".+-proj-.+"}`
	// A flow's destination labels are Cilium's "k8s:cnpg.io/cluster=<name>" and
	// "k8s:app.kubernetes.io/instance=<name>" (MOCO); the names are [a-z0-9-].
	destinationCluster = ` | line_format "{{.dlabels}}"` +
		` | regexp "cnpg[.]io/cluster=(?P<` + labelPostgresCluster + `>[a-z0-9-]+)"` +
		` | regexp "app[.]kubernetes[.]io/instance=(?P<` + labelMySQLCluster + `>[a-z0-9-]+)"`
	flowFields      = ` | json src="flow.IP.source", verdict="flow.verdict", dlabels="flow.destination.labels"`
	droppedTemplate = groupBy + `(count_over_time(` + hubbleStream + flowFields + ` | verdict=~"DROPPED|ERROR"` + destinationCluster + ` [%s]))`
	// A SYN counts when it was let through: a dropped one is already a dropped flow,
	// and a SYN-ACK (ACK set) answers a connection, it does not open one.
	synTemplate = groupBy + `(count_over_time(` + hubbleStream + ` | json src="flow.IP.source", verdict="flow.verdict", syn="flow.l4.TCP.flags.SYN", ack="flow.l4.TCP.flags.ACK", dlabels="flow.destination.labels"` +
		` | syn="true" | ack!="true" | verdict!~"DROPPED|ERROR"` + destinationCluster + ` [%s]))`
	// CNPG writes a JSON line whose record.connection_from is "host:port"; its
	// stream carries the cluster in cnpg_io_cluster. Only SQLSTATE 28P01 (invalid
	// password) counts, so a tenant's own RAISE LOG text cannot add to it.
	postgresTemplate = groupBy + `(count_over_time(` + projectLogs + ` |= "password authentication failed" | json conn="record.connection_from", sqlstate="record.sql_state_code" | __error__="" | sqlstate="28P01" | line_format "{{.conn}}" | regexp "^(?P<src>.+):[0-9]+$" | src!="" | label_format ` + labelPostgresCluster + `="{{.cnpg_io_cluster}}" [%s]))`
	// mysqld logs: Access denied for user 'name'@'host' (using password: YES);
	// MOCO's stream carries the cluster in app_kubernetes_io_instance. A user
	// name may contain @'host', so the host is the last one before "(using password".
	mysqlTemplate = groupBy + `(count_over_time(` + projectLogs + ` |= "Access denied for user" | regexp ".*@'(?P<src>[^']+)' [(]using password: (YES|NO)[)]$" | src!="" | label_format ` + labelMySQLCluster + `="{{.app_kubernetes_io_instance}}" [%s]))`
)

func signals(window Window) []signal {
	span := string(window)
	return []signal{
		{fmt.Sprintf(droppedTemplate, span), func(src *Source, n int64) { src.DroppedFlows += n }},
		{fmt.Sprintf(synTemplate, span), func(src *Source, n int64) { src.SynFlows += n }},
		{fmt.Sprintf(publicDropTemplate, span), func(src *Source, n int64) { src.DroppedFlows += n }},
		{fmt.Sprintf(postgresTemplate, span), addFailedLogin},
		{fmt.Sprintf(mysqlTemplate, span), addFailedLogin},
	}
}

func addFailedLogin(src *Source, n int64) { src.FailedLogins += n }
