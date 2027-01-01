package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// oneObject answers like Kubernetes for a single object: every write gets a new version, and one that names an older version
// or another uid is refused. Like our login on a project's namespace, nobody may update it: only get, create, patch and delete.
type oneObject struct {
	mu   sync.Mutex
	live *unstructured.Unstructured
	// writes counts the versions, made the objects, removes the deletes that were taken.
	writes, made, removes int
	// broken answers everything with an error of the server.
	broken bool
	// finalizer keeps a removed object, marked as being removed.
	finalizer bool
}

func refuse(w http.ResponseWriter, code int, reason metav1.StatusReason) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: reason, Code: int32(code)})
}

func (s *oneObject) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.broken:
		refuse(w, http.StatusInternalServerError, metav1.StatusReasonInternalError)
	case r.Method == http.MethodPut:
		refuse(w, http.StatusForbidden, metav1.StatusReasonForbidden)
	case r.Method == http.MethodPost && s.live != nil:
		refuse(w, http.StatusConflict, metav1.StatusReasonAlreadyExists)
	case r.Method != http.MethodPost && s.live == nil:
		refuse(w, http.StatusNotFound, metav1.StatusReasonNotFound)
	case r.Method == http.MethodDelete:
		s.remove(w, r)
	case r.Method == http.MethodGet:
		s.answer(w)
	default:
		s.write(w, r)
	}
}

func (s *oneObject) answer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.live.Object)
}

func (s *oneObject) write(w http.ResponseWriter, r *http.Request) {
	next, err := s.sent(r)
	if err != nil {
		refuse(w, http.StatusBadRequest, metav1.StatusReasonBadRequest)
		return
	}
	if r.Method == http.MethodPatch && (next.GetResourceVersion() != s.live.GetResourceVersion() || next.GetUID() != s.live.GetUID()) {
		refuse(w, http.StatusConflict, metav1.StatusReasonConflict)
		return
	}
	if r.Method == http.MethodPost {
		s.made++
		next.SetUID(s.uid())
	}
	s.writes++
	next.SetResourceVersion(strconv.Itoa(s.writes))
	s.live = next
	s.answer(w)
}

// sent is the object as it is after the request: the body itself, or the live object with the body's merge patch on it.
func (s *oneObject) sent(r *http.Request) (*unstructured.Unstructured, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	next := &unstructured.Unstructured{}
	if err := json.Unmarshal(body, &next.Object); err != nil || r.Method != http.MethodPatch {
		return next, err
	}
	patch := next.Object
	next = s.live.DeepCopy()
	merge(next.Object, patch)
	return next, nil
}

// merge is a JSON merge patch: null takes a field away, an object goes into the one that is there, all else replaces.
func merge(into, patch map[string]any) {
	for field, value := range patch {
		inner, isObject := value.(map[string]any)
		switch there, _ := into[field].(map[string]any); {
		case value == nil:
			delete(into, field)
		case isObject && there != nil:
			merge(there, inner)
		default:
			into[field] = value
		}
	}
}

func (s *oneObject) uid() (uid types.UID) { return types.UID(fmt.Sprint("uid-", s.made)) }

func (s *oneObject) remove(w http.ResponseWriter, r *http.Request) {
	options := metav1.DeleteOptions{}
	_ = json.NewDecoder(r.Body).Decode(&options)
	if want := options.Preconditions; want != nil && (*want.UID != s.live.GetUID() || *want.ResourceVersion != s.live.GetResourceVersion()) {
		refuse(w, http.StatusConflict, metav1.StatusReasonConflict)
		return
	}
	s.removes++
	if s.finalizer {
		now := metav1.Now()
		s.writes++
		s.live.SetDeletionTimestamp(&now)
		s.live.SetResourceVersion(strconv.Itoa(s.writes))
		s.answer(w)
		return
	}
	s.live = nil
	refuse(w, http.StatusOK, "")
}

func claimObject(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": name}}}
}

func claimServer(t *testing.T) (*oneObject, dynamic.ResourceInterface) {
	t.Helper()
	s := &oneObject{}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	client, err := dynamic.NewForConfig(&rest.Config{Host: server.URL, QPS: -1})
	if err != nil {
		t.Fatal(err)
	}
	return s, client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("p")
}

// makes creates the object for one claim, and comes again while an older one is still there.
func makes(t *testing.T, c Claimed) {
	t.Helper()
	for range 5 {
		done, err := c.Make(context.Background(), claimObject("db"))
		if err != nil {
			t.Fatal(err)
		}
		if done {
			return
		}
	}
	t.Fatal("never made")
}

// A server stands still in the middle of a replacement, another one finishes it, and then the late command comes.
func TestALateCommandDoesNothingToTheNewObject(t *testing.T) {
	for _, at := range []string{"remove", "change"} {
		t.Run(at, func(t *testing.T) {
			s, api := claimServer(t)
			makes(t, Claimed{API: api, Number: 1, Mark: "before"})
			late := Claimed{API: api, Number: 5, Mark: "new", Before: replacedOnce(t, api, at)}
			if err := late.Remove(context.Background(), "db"); !errors.Is(err, storage.ErrOldNumber) {
				t.Errorf("the late remove: %v", err)
			}
			if s.live == nil || s.live.GetUID() != "uid-2" || MadeBy(s.live) != "new" || numberOf(s.live) != 9 {
				t.Errorf("the new object was touched: %+v", s.live)
			}
		})
	}
}

// replacedOnce lets a newer claim replace it all the first time the late one gets there.
func replacedOnce(t *testing.T, api dynamic.ResourceInterface, at string) func(what string) {
	newer, stood := Claimed{API: api, Number: 9, Mark: "new"}, false
	return func(what string) {
		if what != at || stood {
			return
		}
		stood = true
		if err := newer.Remove(context.Background(), "db"); err != nil {
			t.Error(err)
		}
		makes(t, newer)
	}
}

// A late create of an older job lands in the gap between the newer one's remove and its create.
func TestWhatAnOlderJobMadeInTheGapIsReplaced(t *testing.T) {
	s, api := claimServer(t)
	ctx := context.Background()
	older, newer := Claimed{API: api, Number: 5, Mark: "one"}, Claimed{API: api, Number: 9, Mark: "two"}
	makes(t, older)
	if done, err := newer.Make(ctx, claimObject("db")); done || err != nil {
		t.Fatalf("the older job's object was taken for the new one: %v, %v", done, err)
	}
	makes(t, newer)
	if MadeBy(s.live) != "two" || s.made != 2 {
		t.Errorf("there is %+v", s.live)
	}
	if done, err := newer.Make(ctx, claimObject("db")); !done || err != nil || s.made != 2 {
		t.Errorf("a repeat of the same job: %v, %v, %d made", done, err, s.made)
	}
	if done, err := older.Make(ctx, claimObject("db")); done || !errors.Is(err, storage.ErrOldNumber) {
		t.Errorf("the older job again: %v, %v", done, err)
	}
}

func TestWhatIsNotThereIsDone(t *testing.T) {
	_, api := claimServer(t)
	c := Claimed{API: api, Number: 1}
	if err := c.Remove(context.Background(), "db"); err != nil {
		t.Error(err)
	}
	if got, err := c.Change(context.Background(), "db", nil); got != nil || err != nil {
		t.Errorf("%v, %v", got, err)
	}
}

// An object whose removal is under way is not removed twice, and nothing is made beside it.
func TestARemovalUnderWayIsWaitedFor(t *testing.T) {
	s, api := claimServer(t)
	ctx := context.Background()
	makes(t, Claimed{API: api, Number: 1, Mark: "old"})
	s.finalizer = true
	c := Claimed{API: api, Number: 2, Mark: "new"}
	for range 2 {
		if err := c.Remove(ctx, "db"); err != nil {
			t.Fatal(err)
		}
	}
	if done, err := c.Make(ctx, claimObject("db")); done || err != nil {
		t.Errorf("made beside the one that goes: %v, %v", done, err)
	}
	if s.removes != 1 {
		t.Errorf("removed %d times", s.removes)
	}
	// What the same job made and then removed is not taken for the new one either.
	if done, err := (Claimed{API: api, Number: 2, Mark: "old"}).Make(ctx, claimObject("db")); done || err != nil {
		t.Errorf("its own one that goes counts as made: %v, %v", done, err)
	}
}

// Somebody else removes the object between the look and the write: it is gone, which is what was wanted.
func TestWhatGoesMeanwhileIsDone(t *testing.T) {
	for _, at := range []string{"change", "remove"} {
		s, api := claimServer(t)
		makes(t, Claimed{API: api, Number: 1, Mark: "m"})
		c := Claimed{API: api, Number: 2, Before: func(what string) {
			if what == at {
				s.mu.Lock()
				s.live = nil
				s.mu.Unlock()
			}
		}}
		if err := c.Remove(context.Background(), "db"); err != nil {
			t.Errorf("gone before the %s: %v", at, err)
		}
	}
}

// Somebody else, such as the operator, writes to the object between every look and write: an honest step gets through.
func TestAStepGetsThroughBesideABusyOperator(t *testing.T) {
	s, api := claimServer(t)
	makes(t, Claimed{API: api, Number: 1, Mark: "old"})
	busy := 10
	c := Claimed{API: api, Number: 2, Before: func(string) {
		if busy--; busy >= 0 {
			s.mu.Lock()
			s.writes++
			s.live.SetResourceVersion(strconv.Itoa(s.writes))
			s.mu.Unlock()
		}
	}}
	if err := c.Remove(context.Background(), "db"); err != nil || s.live != nil {
		t.Errorf("%v, left %v", err, s.live)
	}
	// one who never stops writing ends in an error, not in a call that never returns
	makes(t, Claimed{API: api, Number: 1, Mark: "old"})
	busy = 1 << 20
	if err := c.Remove(context.Background(), "db"); err == nil || s.live == nil {
		t.Errorf("%v, left %v", err, s.live)
	}
}

func TestAChangeKeepsTheMakersMark(t *testing.T) {
	s, api := claimServer(t)
	makes(t, Claimed{API: api, Number: 1, Mark: "maker"})
	no := errors.New("no")
	c := Claimed{API: api, Number: 2, Mark: "other"}
	if _, err := c.Change(context.Background(), "db", func(*unstructured.Unstructured) error { return no }); !errors.Is(err, no) || numberOf(s.live) != 1 {
		t.Errorf("a change that fails: %v, number %d", err, numberOf(s.live))
	}
	got, err := c.Change(context.Background(), "db", func(o *unstructured.Unstructured) error {
		return unstructured.SetNestedField(o.Object, "yes", "data", "changed")
	})
	if err != nil || MadeBy(got) != "maker" || numberOf(got) != 2 {
		t.Fatalf("%v, %+v", err, got)
	}
	if value, _, _ := unstructured.NestedString(s.live.Object, "data", "changed"); value != "yes" {
		t.Errorf("not changed: %+v", s.live)
	}
}

// A change that looks for another object and does not find it has failed; this object is still there.
func TestAnErrorOfTheChangeItselfIsNotAnObjectThatIsGone(t *testing.T) {
	for _, reason := range []metav1.StatusReason{metav1.StatusReasonNotFound, metav1.StatusReasonConflict} {
		s, api := claimServer(t)
		makes(t, Claimed{API: api, Number: 1, Mark: "maker"})
		asked := 0
		_, err := Claimed{API: api, Number: 2}.Change(context.Background(), "db", func(*unstructured.Unstructured) error {
			asked++
			return &apierrors.StatusError{ErrStatus: metav1.Status{Reason: reason}}
		})
		if apierrors.ReasonForError(err) != reason || asked != 1 || numberOf(s.live) != 1 {
			t.Errorf("%s: %v, asked %d times, number %d", reason, err, asked, numberOf(s.live))
		}
	}
}

// A change may take fields away and set the annotations anew: the number is there all the same, and nobody else's field goes.
func TestTheNumberStaysWhenTheChangeSetsTheAnnotationsAnew(t *testing.T) {
	s, api := claimServer(t)
	made := claimObject("db")
	made.Object["data"] = map[string]any{"goes": "1", "stays": "2"}
	if done, err := (Claimed{API: api, Number: 1, Mark: "maker"}).Make(context.Background(), made); !done || err != nil {
		t.Fatal(done, err)
	}
	_, err := Claimed{API: api, Number: 2}.Change(context.Background(), "db", func(o *unstructured.Unstructured) error {
		o.SetAnnotations(map[string]string{"own": "yes"})
		unstructured.RemoveNestedField(o.Object, "data", "goes")
		return nil
	})
	if err != nil || numberOf(s.live) != 2 || MadeBy(s.live) != "maker" || s.live.GetAnnotations()["own"] != "yes" {
		t.Errorf("%v, %+v", err, s.live)
	}
	if data, _, _ := unstructured.NestedStringMap(s.live.Object, "data"); len(data) != 1 || data["stays"] != "2" {
		t.Errorf("data %v", data)
	}
}

// A customer's database from before the numbers carries no mark: a create finds it and leaves it alone.
func TestACreateDoesNotRemoveAnObjectWithoutAMark(t *testing.T) {
	s, api := claimServer(t)
	if _, err := api.Create(context.Background(), claimObject("db"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if done, err := (Claimed{API: api, Number: 2, Mark: "new"}).Make(context.Background(), claimObject("db")); done || !errors.Is(err, ErrUnmarked) {
			t.Errorf("%v, %v", done, err)
		}
	}
	if s.live == nil || s.live.GetUID() != "uid-1" {
		t.Errorf("there is %+v", s.live)
	}
}

func TestAnErrorOfKubernetesIsPassedOn(t *testing.T) {
	s, api := claimServer(t)
	makes(t, Claimed{API: api, Number: 1})
	s.broken = true
	c := Claimed{API: api, Number: 2}
	if err := c.Remove(context.Background(), "db"); err == nil {
		t.Error("the remove counts as done")
	}
	if done, err := c.Make(context.Background(), claimObject("db")); done || err == nil {
		t.Errorf("the create: %v, %v", done, err)
	}
}
