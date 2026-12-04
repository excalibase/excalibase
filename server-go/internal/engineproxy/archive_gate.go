package engineproxy

import "net/http"

// componentPreDeploy is a one-off pre-deploy command container.
const componentPreDeploy = "app-predeploy"

// isAppContainer reports whether a container runs a customer's app or its pre-deploy command.
func isAppContainer(labels map[string]string) bool {
	switch labels[componentLabel] {
	case componentApp, componentPreDeploy:
		return true
	case "":
		return labels[AppLabel] != ""
	}
	return false
}

// authorizeArchive narrows the archive calls. Provisioning never writes into an app or pre-deploy
// container, nor reads one: it reads the collect step of a build. Copying into a shared volume's
// filler is final once the volume is marked ready.
func (h *Handler) authorizeArchive(r *http.Request, target managedContainer) error {
	if isAppContainer(target.Labels) {
		return refuse("an app container takes no %s of an archive", r.Method)
	}
	if err := authorizeFunctionArchive(r.Method, target.Labels); err != nil {
		return err
	}
	if r.Method != http.MethodPut || target.Labels[SharedFillLabel] != "true" {
		return nil
	}
	for _, name := range target.Volumes {
		if err := h.requireUnfilled(r.Context(), name); err != nil {
			return err
		}
	}
	return nil
}

// authorizeFunctionArchive: a function runtime's files, its secret among them, are never read or written
// through the proxy, and its secret volume's filler is only written to.
func authorizeFunctionArchive(method string, labels map[string]string) error {
	switch {
	case labels[componentLabel] == ComponentFunctionRuntime:
		return refuse("a function runtime takes no %s of an archive", method)
	case labels[componentLabel] == componentFunctionFiller && method != http.MethodPut:
		return refuse("a function's secret filler takes only a PUT of an archive, not %s", method)
	}
	return nil
}
