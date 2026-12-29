// Package planbudget holds the CPU, memory and disk an organization may reserve
// across its services, and decides whether one more reservation fits.
package planbudget

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
)

// Size is a reserved amount: what a service is sized to, or what an org may hold.
type Size struct {
	CPUMilli    int64 `json:"cpuMilli"`
	MemoryBytes int64 `json:"memoryBytes"`
	DiskBytes   int64 `json:"diskBytes"`
	// Services counts databases, apps and a functions runtime; a database with
	// several copies is one service.
	Services int64 `json:"services"`
}

func (s Size) Add(o Size) Size {
	return Size{s.CPUMilli + o.CPUMilli, s.MemoryBytes + o.MemoryBytes, s.DiskBytes + o.DiskBytes, s.Services + o.Services}
}

func (s Size) Sub(o Size) Size {
	return Size{s.CPUMilli - o.CPUMilli, s.MemoryBytes - o.MemoryBytes, s.DiskBytes - o.DiskBytes, s.Services - o.Services}
}

// Times scales a per-copy size by the number of copies or replicas. The service
// count does not scale: copies of one database are one service.
func (s Size) Times(n int64) Size {
	return Size{s.CPUMilli * n, s.MemoryBytes * n, s.DiskBytes * n, s.Services}
}

func (s Size) IsZero() bool { return s == Size{} }

// Refusal is the answer when a growth step does not fit. Every number is the
// user's own: never server capacity.
type Refusal struct {
	Dimension string
	Need      Size
	Left      Size
	Budget    Size
	// Step is everything the refused step asked for, in every dimension, not only the one that did not fit.
	Step Size
	// CreditExhausted says the ceiling is the free allowance because the org's
	// credit is used up, not the plan's own budget.
	CreditExhausted bool
	// NothingHeld says the org holds no service, so none can be paused or deleted to make room.
	NothingHeld bool
	// NeedsTerms says the ceiling is the free allowance because the org's owner never accepted the credit
	// terms, so no credit was ever given: the credit is not used up, the terms come first.
	NeedsTerms bool
	// Waiting is what projects waiting for their deletion still hold of a refused disk step.
	Waiting []Holding
}

// Holding is all the disk one project waiting for its deletion still holds: its database and its apps.
type Holding struct {
	ProjectID string
	Name      string
	// Databaseless marks a project of apps only: it has no database name to hide.
	Databaseless bool
	DiskBytes    int64
}

// Rights says what one reader may do with a waiting project: see it named, and delete it.
type Rights = func(projectID string, databaseless bool) (see, remove bool)

// maxNamedWaiting is how many waiting projects a refusal names before it sums up the rest.
const maxNamedWaiting = 10

// Error names no project: it is stored as a failure reason and read by people who may not see that project.
func (r *Refusal) Error() string {
	return r.Message(nil)
}

// CustomerSentence is what is stored and read where the refusal is not answered to the caller.
func (r *Refusal) CustomerSentence() string { return r.Error() }

// Message is Error for one reader: a project waiting for deletion is named only if they may see it, and a
// reader who may not delete them all is told once who can. "; " parts the projects, "," the parts of one.
func (r *Refusal) Message(rights Rights) string {
	text := r.numbers()
	shown := r.Waiting[:min(len(r.Waiting), maxNamedWaiting)]
	kept := 0
	for _, held := range shown {
		entry, removable := held.entry(rights)
		text += "; " + entry
		if !removable {
			kept++
		}
	}
	if len(r.Waiting) > maxNamedWaiting {
		var rest int64
		for _, held := range r.Waiting[maxNamedWaiting:] {
			rest += held.DiskBytes
		}
		text += fmt.Sprintf("; and %d more waiting for deletion, holding %s of disk", len(r.Waiting)-maxNamedWaiting, formatBytes(rest))
	}
	return text + whoCanDelete(kept, len(shown))
}

// whoCanDelete is said when the reader may not delete kept of the shown projects.
func whoCanDelete(kept, shown int) string {
	which := "them"
	switch {
	case kept == 0:
		return ""
	case kept < shown:
		which = "the others"
	case shown == 1:
		which = "it"
	}
	return ". An admin of the organisation can delete " + which + " now"
}

// entry is one waiting project as this reader reads it, and whether they may delete it.
func (h Holding) entry(rights Rights) (string, bool) {
	var see, remove bool
	if rights != nil {
		see, remove = rights(h.ProjectID, h.Databaseless)
	}
	name, way := "a deleted project", ""
	if see {
		name = h.Name
	}
	if remove {
		way = ", which delete now frees"
	}
	return fmt.Sprintf("%s is waiting for deletion and still holds %s of disk%s", name, formatBytes(h.DiskBytes), way), remove
}

func (r *Refusal) numbers() string {
	if r.NeedsTerms {
		return fmt.Sprintf("accept the credit terms first, then your credit applies: this needs %s more %s but only %s is left of your free allowance",
			r.amount(r.Need), r.Dimension, r.amount(r.Left))
	}
	if r.CreditExhausted {
		text := fmt.Sprintf("your credit is used up, so this cannot start or grow: it needs %s more %s but only %s is left of your free allowance. Contact support to add credit",
			r.amount(r.Need), r.Dimension, r.amount(r.Left))
		if r.NothingHeld {
			return text
		}
		return text + ", or pause or delete other services"
	}
	return fmt.Sprintf("plan budget exceeded: this needs %s more %s but only %s is left (your plan allows %s)",
		r.amount(r.Need), r.Dimension, r.amount(r.Left), r.amount(r.Budget))
}

// nameWaiting adds to a disk refusal the projects waiting for deletion that still hold some of it.
func nameWaiting(err error, services []ServiceUse) error {
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Dimension != diskDim.name {
		return err
	}
	disk := map[string]int64{}
	for _, service := range services {
		disk[service.ProjectID] += service.Size.DiskBytes
	}
	for _, service := range services {
		if service.Waiting && disk[service.ProjectID] > 0 {
			refusal.Waiting = append(refusal.Waiting, Holding{ProjectID: service.ProjectID, Name: service.Name, Databaseless: service.Databaseless, DiskBytes: disk[service.ProjectID]})
		}
	}
	return err
}

func (r *Refusal) amount(s Size) string {
	switch r.Dimension {
	case "CPU":
		return fmt.Sprintf("%.2f vCPU", float64(s.CPUMilli)/1000)
	case "memory":
		return formatBytes(s.MemoryBytes)
	case "services":
		return fmt.Sprintf("%d", s.Services)
	default:
		return formatBytes(s.DiskBytes)
	}
}

func formatBytes(n int64) string {
	const mib = int64(1) << 20
	const gib = int64(1) << 30
	if n >= gib && n%gib == 0 {
		return fmt.Sprintf("%d GiB", n/gib)
	}
	return fmt.Sprintf("%d MiB", n/mib)
}

// Decide says whether delta fits under ceiling on top of used. A dimension that
// does not grow is never refused, so shrinking, deleting and pausing pass even
// for an org already over its budget.
func Decide(used, delta, ceiling Size) error {
	for _, d := range []dimension{cpuDim, memoryDim, diskDim, servicesDim} {
		add := d.get(delta)
		if add <= 0 {
			continue
		}
		left := d.get(ceiling) - d.get(used)
		if add > left {
			return &Refusal{Dimension: d.name, Need: d.only(add), Left: d.only(max(left, 0)), Budget: ceiling, Step: delta}
		}
	}
	return nil
}

type dimension struct {
	name string
	get  func(Size) int64
	only func(int64) Size
}

var (
	cpuDim      = dimension{"CPU", func(s Size) int64 { return s.CPUMilli }, func(n int64) Size { return Size{CPUMilli: n} }}
	memoryDim   = dimension{"memory", func(s Size) int64 { return s.MemoryBytes }, func(n int64) Size { return Size{MemoryBytes: n} }}
	servicesDim = dimension{"services", func(s Size) int64 { return s.Services }, func(n int64) Size { return Size{Services: n} }}
	diskDim     = dimension{"disk", func(s Size) int64 { return s.DiskBytes }, func(n int64) Size { return Size{DiskBytes: n} }}
)

// ParseCPUMilli reads a Kubernetes quantity of CPU: "0.5", "2" or "250m", and
// anything else the admin tier editor accepts.
func ParseCPUMilli(text string) (int64, error) {
	quantity, err := resource.ParseQuantity(strings.TrimSpace(text))
	if err != nil || quantity.Sign() < 0 {
		return 0, fmt.Errorf("cpu %q is not a quantity", text)
	}
	return quantity.MilliValue(), nil
}

// ParseBytes reads a Kubernetes quantity of bytes: "512Mi", "1.5Gi", "4G" or
// plain bytes, and anything else the admin tier editor accepts.
func ParseBytes(text string) (int64, error) {
	quantity, err := resource.ParseQuantity(strings.TrimSpace(text))
	if err != nil || quantity.Sign() < 0 {
		return 0, fmt.Errorf("size %q is not a quantity", text)
	}
	return quantity.Value(), nil
}
