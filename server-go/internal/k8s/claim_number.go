package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/jsonmergepatch"
	"k8s.io/client-go/dynamic"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ClaimNumber and ClaimMark are on every object a dangerous step makes, changes or removes: the number of the claim that
// touched it last, and the job that made it.
const (
	ClaimNumber = "excalibase.io/claim-number"
	ClaimMark   = "excalibase.io/claim-job"
)

const claimWrites = 20

// ErrUnmarked: the object is there and no job's mark is on it, so it may be a customer's running one. Nothing is done to it.
var ErrUnmarked = errors.New("an object without a job's mark is there already")

// Claimed does things to one object for one claim. Kubernetes itself refuses each write when anybody wrote since it was
// read, so a call that arrives late does nothing, however late it is.
type Claimed struct {
	API    dynamic.ResourceInterface
	Number int64
	Mark   string
	// Before is called between the last look and the write; for tests.
	Before func(what string)
}

func numberOf(o *unstructured.Unstructured) int64 {
	n, _ := strconv.ParseInt(o.GetAnnotations()[ClaimNumber], 10, 64)
	return n
}

// MadeBy is the mark of the job that made the object.
func MadeBy(o *unstructured.Unstructured) string { return o.GetAnnotations()[ClaimMark] }

func (c Claimed) before(what string) {
	if c.Before != nil {
		c.Before(what)
	}
}

// Change shows the number on the object together with change (nil: only the number). nil, nil: there is no such object. An
// error of change itself comes back as it is, also when it is about another object that is not there.
func (c Claimed) Change(ctx context.Context, name string, change func(*unstructured.Unstructured) error) (*unstructured.Unstructured, error) {
	var err error
	for range claimWrites {
		var saved *unstructured.Unstructured
		var again bool
		if saved, again, err = c.changeOnce(ctx, name, change); !again {
			return saved, err
		}
	}
	return nil, err
}

// changeOnce is one look and one write; again: somebody wrote in between.
func (c Claimed) changeOnce(ctx context.Context, name string, change func(*unstructured.Unstructured) error) (saved *unstructured.Unstructured, again bool, err error) {
	live, err := c.API.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if numberOf(live) > c.Number {
		return nil, false, storage.ErrOldNumber
	}
	next := live.DeepCopy()
	if change != nil {
		if err := change(next); err != nil {
			return nil, false, err
		}
	}
	// After the change, which may have set the annotations anew.
	c.stamp(next, MadeBy(live))
	patch, err := onlyAsSeen(live, next)
	if err != nil {
		return nil, false, err
	}
	c.before("change")
	saved, err = c.API.Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil, false, nil
	case err != nil:
		return nil, apierrors.IsConflict(err), err
	}
	return saved, false, nil
}

// onlyAsSeen is the patch from live to next that Kubernetes takes only while the object is still the one that was read. A
// patch and not an update, which our login may not do to a project's namespace.
func onlyAsSeen(live, next *unstructured.Unstructured) ([]byte, error) {
	was, err := live.MarshalJSON()
	if err != nil {
		return nil, err
	}
	wanted, err := next.MarshalJSON()
	if err != nil {
		return nil, err
	}
	raw, err := jsonmergepatch.CreateThreeWayJSONMergePatch(was, wanted, was)
	if err != nil {
		return nil, err
	}
	patch := map[string]any{}
	if err := json.Unmarshal(raw, &patch); err != nil {
		return nil, err
	}
	for field, value := range map[string]string{"uid": string(live.GetUID()), "resourceVersion": live.GetResourceVersion()} {
		if err := unstructured.SetNestedField(patch, value, metadataField, field); err != nil {
			return nil, err
		}
	}
	return json.Marshal(patch)
}

func (c Claimed) stamp(o *unstructured.Unstructured, mark string) {
	notes := o.GetAnnotations()
	if notes == nil {
		notes = map[string]string{}
	}
	notes[ClaimNumber], notes[ClaimMark] = strconv.FormatInt(c.Number, 10), mark
	o.SetAnnotations(notes)
}

// Remove deletes the object as it was after the number was shown on it; gone is done.
func (c Claimed) Remove(ctx context.Context, name string) error {
	var err error
	for range claimWrites {
		var live *unstructured.Unstructured
		live, err = c.Change(ctx, name, nil)
		if err != nil || live == nil || live.GetDeletionTimestamp() != nil {
			return err
		}
		uid, version, background := live.GetUID(), live.GetResourceVersion(), metav1.DeletePropagationBackground
		c.before("remove")
		err = c.API.Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &background, Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &version}})
		if err == nil || apierrors.IsNotFound(err) {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

// Make creates the object. One that is there already is taken over when this job made it; one that another job made, a late
// create of an older claim, is removed, and the caller comes again. One without a mark is left alone: ErrUnmarked.
func (c Claimed) Make(ctx context.Context, o *unstructured.Unstructured) (done bool, err error) {
	o = o.DeepCopy()
	c.stamp(o, c.Mark)
	c.before("make")
	if _, err = c.API.Create(ctx, o, metav1.CreateOptions{}); err == nil {
		return true, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return false, err
	}
	live, err := c.Change(ctx, o.GetName(), nil)
	switch {
	case err != nil || live == nil || live.GetDeletionTimestamp() != nil:
		return false, err
	case MadeBy(live) == "":
		return false, ErrUnmarked
	case MadeBy(live) == c.Mark:
		return true, nil
	}
	if err := c.Remove(ctx, o.GetName()); err != nil {
		return false, fmt.Errorf("remove what an older claim made: %w", err)
	}
	return false, nil
}
