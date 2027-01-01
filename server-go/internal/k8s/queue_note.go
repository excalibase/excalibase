package k8s

import (
	"context"
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// QueueNoteName is the ConfigMap in our own namespace that keeps the queue's highest number outside our database. Without
// it, and with a number in the database, the queue takes the database for one from a backup and waits for staff.
const (
	QueueNoteName = "excalibase-queue-note"
	queueNoteKey  = "number"
)

// QueueNote is the note outside (duework.Witness).
type QueueNote struct {
	Client    kubernetes.Interface
	Namespace string
	// Missing is what Seen answers when there is no note.
	Missing int64
}

// Seen reads the number. A note nobody can read as a number is an error, never "missing" and never 0.
func (n QueueNote) Seen(ctx context.Context) (int64, error) {
	note, err := n.Client.CoreV1().ConfigMaps(n.Namespace).Get(ctx, QueueNoteName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return n.Missing, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the queue's note: %w", err)
	}
	return parseNote(note)
}

func parseNote(note *corev1.ConfigMap) (int64, error) {
	number, err := strconv.ParseInt(note.Data[queueNoteKey], 10, 64)
	if err != nil || number < 0 {
		return 0, fmt.Errorf("the queue's note does not hold a number: %q", note.Data[queueNoteKey])
	}
	return number, nil
}

// MayWrite asks the cluster whether we could make the note and change it, without doing either.
func (n QueueNote) MayWrite(ctx context.Context) error {
	maps, try := n.Client.CoreV1().ConfigMaps(n.Namespace), []string{metav1.DryRunAll}
	note := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QueueNoteName, Namespace: n.Namespace}, Data: map[string]string{queueNoteKey: "0"}}
	if _, err := maps.Create(ctx, note, metav1.CreateOptions{DryRun: try}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("try to make the queue's note: %w", err)
	}
	if _, err := maps.Update(ctx, note, metav1.UpdateOptions{DryRun: try}); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("try to change the queue's note: %w", err)
	}
	return nil
}

// Raise writes the number unless a higher one stands there. Kubernetes refuses the write when another server came first
// (resourceVersion); then it is read and compared again.
func (n QueueNote) Raise(ctx context.Context, number int64) error {
	maps := n.Client.CoreV1().ConfigMaps(n.Namespace)
	again := func(err error) bool { return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err) }
	return retry.OnError(retry.DefaultBackoff, again, func() error {
		note, err := maps.Get(ctx, QueueNoteName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = maps.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QueueNoteName, Namespace: n.Namespace},
				Data: map[string]string{queueNoteKey: strconv.FormatInt(number, 10)}}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if seen, err := parseNote(note); err != nil || seen >= number {
			return err
		}
		next := note.DeepCopy()
		next.Data[queueNoteKey] = strconv.FormatInt(number, 10)
		_, err = maps.Update(ctx, next, metav1.UpdateOptions{})
		return err
	})
}
