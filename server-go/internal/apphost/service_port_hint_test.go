package apphost

import (
	"strings"
	"testing"
)

const redisHint = "Its image names port 6379, which is usually a database, a cache or a queue and not a web page. If so, in Studio change its kind to Internal service with the internal port 6379 and deploy again. The project's other apps reach it once the private network is on, in the project's settings. Otherwise its image names port 6379: if your app listens there, change the port to 6379 and deploy again."

func TestPortHint_SaysWhatToDoWithADatabaseOrAQueue(t *testing.T) {
	if got := NewPortNotice(8080, []int32{6379}).Message; got != "Your app runs, but nothing answers on port 8080 yet. "+redisHint+" If it is still starting, wait." {
		t.Error(got)
	}
	if got := PortFailure(8080, []int32{6379}); got != "Your app did not answer on port 8080, although it was running. "+redisHint {
		t.Error(got)
	}
}

// The ports are what the official images name (read from their registry in January 2027).
func TestPortHint_KnowsTheUsualImages(t *testing.T) {
	for image, tt := range map[string]struct {
		ports   []int32
		service bool
	}{
		"redis:7.4":                        {[]int32{6379}, true},
		"postgres:17":                      {[]int32{5432}, true},
		"mongo:7":                          {[]int32{27017}, true},
		"mysql:8.4":                        {[]int32{3306, 33060}, true},
		"rabbitmq:3.13":                    {[]int32{4369, 5671, 5672, 15691, 15692, 25672}, true},
		"nats:2":                           {[]int32{4222, 6222, 8222}, true},
		"a web page with a database in it": {[]int32{80, 5432}, false},
		"a web port after more ports than are named": {[]int32{1433, 3306, 4222, 5432, 5672, 8080}, false},
		"a web page": {[]int32{3000}, false},
		"a port nobody knows, which keeps the old words": {[]int32{7777}, false},
	} {
		t.Run(image, func(t *testing.T) {
			for _, got := range []string{NewPortNotice(9999, tt.ports).Message, PortFailure(9999, tt.ports)} {
				if strings.Contains(got, "Internal service") != tt.service {
					t.Errorf("names Internal service = %v, want %v: %s", !tt.service, tt.service, got)
				}
			}
		})
	}
}

func TestValidate_AnInternalPortThatIsTheHTTPPortSaysWhatToDo(t *testing.T) {
	app := argsApp(nil)
	app.InternalPorts = []InternalPort{{Port: app.Port, Protocol: "TCP"}}
	const want = "port 6379 is already the app's HTTP port; if the app serves no web pages, make it an internal service, which has no HTTP port, in Studio or over the API. The project's other apps reach it once the private network is on, in the project's settings. Otherwise choose another internal port"
	if err := app.Validate(); err == nil || err.Error() != want {
		t.Errorf("%v", err)
	}
	app.Internal, app.Port = true, 0
	if err := app.Validate(); err != nil {
		t.Errorf("as an internal service: %v", err)
	}
}

func TestValidate_AStartCommandMayHaveEmptyWords(t *testing.T) {
	if err := argsApp([]string{"redis-server", "--save", "", "--appendonly", "no"}).Validate(); err != nil {
		t.Errorf(`--save "": %v`, err)
	}
	const want = "the first word of the start command is empty; name what to start, or leave the command out to use the image's own"
	if err := argsApp([]string{"", "--save"}).Validate(); err == nil || err.Error() != want {
		t.Errorf("first word: %v", err)
	}
}
