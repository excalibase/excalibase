package apphost

import "testing"

// A deploy renders the app it belongs to: a pull request's preview stays a preview, an ordinary app stays one.
func TestDeployConfig_ToAppOfKeepsWhetherTheAppIsAPreview(t *testing.T) {
	config := DeployConfig{Image: "web:1", Port: 8080, Replicas: 1}
	preview := &App{ID: "pv-1", ProjectID: "proj", Name: "pv-vmkgcrkkpau5voirbieow2ddny", PreviewOf: "parent"}
	if got := config.ToAppOf(preview, preview.Name); got.PreviewOf != "parent" || got.ID != "pv-1" || got.ProjectID != "proj" {
		t.Fatalf("a preview rendered as %+v", got)
	}
	plain := &App{ID: "a", ProjectID: "proj", Name: "web"}
	if got := config.ToAppOf(plain, "web"); got.PreviewOf != "" {
		t.Fatalf("an ordinary app rendered as a preview: %+v", got)
	}
}
