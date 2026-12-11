package handler

// ProjectDeleting is how the provisioning service tells this replica a
// project has been claimed for teardown. It drops the project's cached
// runtime client, so the next invocation takes the cold path — which reads
// the project's row and refuses it. A teardown another pod started is seen by
// the guard's own read in runtimeClientFor.
func (h *FunctionHandler) ProjectDeleting(projectID string) {
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	delete(h.clients, projectID)
}
