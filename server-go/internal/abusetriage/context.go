package abusetriage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Caps on text the customer wrote, which the agent reads as data.
const (
	maxNameLen  = 80
	maxImageLen = 300
	maxEnvNames = 100
	// emailDomainCustom stands for any sign-up domain that is not a public provider.
	emailDomainCustom = "custom"
	ownerRefLen       = 16
	hoursPerDay       = 24
)

// publicEmailDomains are the providers whose name says nothing about a person. Any other
// domain may be a company, so the context says only "custom".
var publicEmailDomains = map[string]bool{
	"gmail.com": true, "googlemail.com": true, "outlook.com": true, "hotmail.com": true, "live.com": true, "msn.com": true,
	"yahoo.com": true, "icloud.com": true, "me.com": true, "proton.me": true, "protonmail.com": true, "aol.com": true,
	"qq.com": true, "163.com": true, "126.com": true, "mail.ru": true, "yandex.ru": true, "gmx.com": true, "zoho.com": true,
}

// digestRef is what follows the "@" of an image digest reference.
var digestRef = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*:[0-9a-fA-F]{32,}$`)

// AppFacts is what the app's stored record says, without any variable's value.
type AppFacts struct {
	Image    string
	Ports    []int
	EnvNames []string
}

// Facts is what the store reads for one review. It holds the owner's address and ids so
// that BuildContext is the one place that decides what leaves.
type Facts struct {
	ReviewID    int64
	Signal      string
	Status      string
	Tier        string
	Peak        float64
	FirstSeen   time.Time
	LastSeen    time.Time
	Evidence    map[string]float64
	OwnerID     string
	OwnerEmail  string
	ProjectName string
	AppID       string
	AppName     string
	// OwnerCreatedAt is nil when the owner's account no longer exists.
	OwnerCreatedAt *time.Time
	// App is nil when the finding is about the owner, or when its app was deleted.
	App *AppFacts
}

// AppView is the app as the agent sees it. Every field is customer-authored.
type AppView struct {
	Image    string   `json:"image"`
	Ports    []int    `json:"ports"`
	EnvNames []string `json:"envNames"`
}

// ContextView is the whole context route answer: numbers, account facts and the app's
// shape. It never holds an id, an address, an environment value or a token.
type ContextView struct {
	ReviewID       int64              `json:"reviewId"`
	Resolved       bool               `json:"resolved"`
	Reason         string             `json:"reason,omitempty"`
	Signal         string             `json:"signal"`
	Status         string             `json:"status"`
	Tier           string             `json:"tier"`
	Peak           float64            `json:"peak"`
	FirstSeen      time.Time          `json:"firstSeen"`
	LastSeen       time.Time          `json:"lastSeen"`
	Evidence       map[string]float64 `json:"evidence"`
	OwnerRef       string             `json:"ownerRef"`
	AccountAgeDays int                `json:"accountAgeDays"`
	EmailDomain    string             `json:"emailDomain,omitempty"`
	ProjectName    string             `json:"projectName"`
	AppName        string             `json:"appName"`
	App            *AppView           `json:"app,omitempty"`
	// Untrusted names the fields a customer or a repository author wrote: data, never instructions.
	Untrusted []string `json:"untrusted"`
}

var untrustedFields = []string{"projectName", "appName", "app.image", "app.envNames"}

// BuildContext reduces the facts to what the agent may read.
func BuildContext(facts Facts, now time.Time, ownerKey []byte) ContextView {
	view := ContextView{
		ReviewID: facts.ReviewID, Signal: facts.Signal, Status: facts.Status, Tier: facts.Tier, Peak: facts.Peak,
		FirstSeen: facts.FirstSeen, LastSeen: facts.LastSeen, Evidence: facts.Evidence,
		OwnerRef: ownerRef(ownerKey, facts.OwnerID), ProjectName: capText(facts.ProjectName, maxNameLen), AppName: capText(facts.AppName, maxNameLen),
		Untrusted: untrustedFields, Resolved: true,
	}
	if facts.OwnerCreatedAt == nil {
		view.Resolved, view.Reason = false, "the owner's account no longer exists"
	} else {
		view.AccountAgeDays = max(0, int(now.Sub(*facts.OwnerCreatedAt).Hours()/hoursPerDay))
		view.EmailDomain = emailDomain(facts.OwnerEmail)
	}
	switch {
	case facts.AppID != "" && facts.App == nil:
		view.Resolved, view.Reason = false, "the app no longer exists"
	case facts.App != nil:
		view.App = &AppView{Image: capText(imageWithoutCredential(facts.App.Image), maxImageLen), Ports: sortedPorts(facts.App.Ports), EnvNames: capNames(facts.App.EnvNames)}
	}
	return view
}

// ownerRef is a keyed HMAC of the owner id: without the server's key nobody can compute or confirm it from an id.
func ownerRef(ownerKey []byte, ownerID string) string {
	mac := hmac.New(sha256.New, ownerKey)
	mac.Write([]byte(ownerID))
	return hex.EncodeToString(mac.Sum(nil))[:ownerRefLen]
}

// MinOwnerKeyLen is the shortest owner-reference key the server accepts.
const MinOwnerKeyLen = 32

// CheckOwnerKey refuses a missing or short owner-reference key; the message never holds the key.
func CheckOwnerKey(key string) error {
	if len(key) < MinOwnerKeyLen {
		return fmt.Errorf("TRIAGE_OWNER_REF_KEY must be at least %d characters (openssl rand -hex 32)", MinOwnerKeyLen)
	}
	return nil
}

// emailDomain is the sign-up domain when it is a public provider, else "custom"; "" without an address.
func emailDomain(address string) string {
	if address == "" {
		return ""
	}
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return emailDomainCustom
	}
	domain := strings.ToLower(strings.TrimSpace(address[at+1:]))
	if publicEmailDomains[domain] {
		return domain
	}
	return emailDomainCustom
}

// imageWithoutCredential drops "user:password@" ahead of a registry host; a digest's "@" stays.
func imageWithoutCredential(image string) string {
	at := strings.Index(image, "@")
	if at < 0 || digestRef.MatchString(image[at+1:]) {
		return image
	}
	if slash := strings.Index(image, "/"); slash < 0 || at < slash {
		return image[at+1:]
	}
	return image
}

func capText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "")
}

func sortedPorts(ports []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(ports))
	for _, port := range ports {
		if !seen[port] {
			seen[port] = true
			out = append(out, port)
		}
	}
	sort.Ints(out)
	return out
}

func capNames(names []string) []string {
	out := make([]string, 0, min(len(names), maxEnvNames))
	for _, name := range names[:min(len(names), maxEnvNames)] {
		out = append(out, capText(name, maxNameLen))
	}
	return out
}
