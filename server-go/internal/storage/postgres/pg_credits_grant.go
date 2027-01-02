package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// creditGrantLockSpace serialises sign-up grants, so an identity is checked
// against every grant already committed.
const creditGrantLockSpace = 866

// claimKindEmail is the claim_kind of an address claim.
const claimKindEmail = "email"

const creditTrialKeyFormat = "grant_trial:user:%s"

func (s *Store) AcceptCreditTerms(ctx context.Context, userID, version string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO credit_terms_acceptances (user_id, terms_version, accepted_at) VALUES ($1, $2, $3)
		 ON CONFLICT (user_id) DO UPDATE SET terms_version = EXCLUDED.terms_version, accepted_at = EXCLUDED.accepted_at`,
		userID, version, now.UTC())
	return err
}

// CreditTermsVersion is the terms version the person accepted, or "".
func (s *Store) CreditTermsVersion(ctx context.Context, userID string) (string, error) {
	var version string
	err := s.db.QueryRowContext(ctx, `SELECT terms_version FROM credit_terms_acceptances WHERE user_id = $1`, userID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return version, err
}

type grantCandidate struct {
	verified, active bool
	email            string
	acceptedVersion  string
	acceptedAt       time.Time
}

func loadGrantCandidate(ctx context.Context, tx *sql.Tx, userID string) (grantCandidate, error) {
	var candidate grantCandidate
	var accepted sql.NullTime
	var version sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT u.email_verified_at IS NOT NULL,
		        u.active AND COALESCE(NULLIF(u.kind, ''), 'human') = 'human' AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id),
		        lower(btrim(u.email)), t.terms_version, t.accepted_at
		 FROM users u LEFT JOIN credit_terms_acceptances t ON t.user_id = u.id WHERE u.id = $1`, userID).
		Scan(&candidate.verified, &candidate.active, &candidate.email, &version, &accepted)
	if errors.Is(err, sql.ErrNoRows) {
		return candidate, credits.ErrUserNotFound
	}
	candidate.acceptedVersion, candidate.acceptedAt = version.String, accepted.Time
	return candidate, err
}

// grantPlan is what the checks before a grant found.
type grantPlan struct {
	// refusal is the outcome when the person cannot be granted now; empty when they can.
	refusal    credits.GrantOutcome
	orgID      string
	identities []claimKey
}

func (s *Store) GrantCreditTrial(ctx context.Context, userID string, rules credits.Rules, now time.Time) (credits.GrantResult, error) {
	result := credits.GrantResult{Outcome: credits.OutcomeNotEligible}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, 0)`, creditGrantLockSpace); err != nil {
		return result, err
	}
	candidate, err := loadGrantCandidate(ctx, tx, userID)
	if errors.Is(err, credits.ErrUserNotFound) {
		return result, errors.Join(err, tx.Commit())
	}
	if err != nil {
		return result, err
	}
	plan, err := planGrant(ctx, tx, userID, rules, candidate, s.emailHasher)
	if err != nil {
		return result, err
	}
	if plan.refusal != "" {
		if plan.refusal == credits.OutcomeIdentityClaimed {
			err = recordRefusedGrant(ctx, tx, userID, plan.orgID, now)
		}
		return credits.GrantResult{Outcome: plan.refusal, OrgID: plan.orgID}, commitUnless(tx, err)
	}
	result.OrgID = plan.orgID
	entryID, err := writeTrialGrant(ctx, tx, trialGrantParams{userID: userID, orgID: plan.orgID, rules: rules, candidate: candidate, identities: plan.identities, now: now})
	if err != nil {
		return result, err
	}
	result.Outcome, result.EntryID = credits.OutcomeGranted, entryID
	return result, tx.Commit()
}

func planGrant(ctx context.Context, tx *sql.Tx, userID string, rules credits.Rules, candidate grantCandidate, hasher *emailhash.Hasher) (grantPlan, error) {
	if early, done := candidate.verdict(rules); done {
		return grantPlan{refusal: early}, nil
	}
	if claimed, err := userClaimOutcome(ctx, tx, userID); err != nil || claimed != "" {
		return grantPlan{refusal: claimed}, err
	}
	orgID, err := freeOrgOf(ctx, tx, userID)
	if err != nil {
		return grantPlan{}, err
	}
	if orgID == "" {
		return grantPlan{refusal: credits.OutcomeNoFreeOrg}, nil
	}
	identities, err := linkedClaimableIdentities(ctx, tx, userID)
	if err != nil {
		return grantPlan{}, err
	}
	// The exact address, lower-cased and nothing else, so a deleted account's address cannot earn again.
	identities = append(identities, claimKey{claimKindEmail, candidate.email})
	// A claim of an account deleted 9 days ago holds the keyed digest of its address instead (EXC-1111d); the plain
	// claim is checked always, the digest whenever the key is set.
	lookups := identities
	if hasher != nil {
		lookups = append(slices.Clone(identities), claimKey{claimKindEmail, hasher.Hash(candidate.email)})
	}
	taken, err := identityAlreadyClaimed(ctx, tx, userID, lookups)
	if err != nil || taken {
		return grantPlan{refusal: credits.OutcomeIdentityClaimed, orgID: orgID}, err
	}
	return grantPlan{orgID: orgID, identities: identities}, nil
}

// commitUnless commits when nothing failed, so a refusal is kept while an
// error leaves nothing behind.
func commitUnless(tx *sql.Tx, err error) error {
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (c grantCandidate) verdict(rules credits.Rules) (credits.GrantOutcome, bool) {
	switch {
	case !c.verified || !c.active:
		return credits.OutcomeNotEligible, true
	case c.acceptedVersion != rules.TermsVersion:
		return credits.OutcomeNeedsTerms, true
	}
	return "", false
}

// userClaimOutcome is what an earlier attempt already decided for the person.
func userClaimOutcome(ctx context.Context, tx *sql.Tx, userID string) (credits.GrantOutcome, error) {
	var entry sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT entry_id FROM credit_grant_claims WHERE claim_kind = 'user' AND claim_value = $1`, userID).Scan(&entry)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", err
	case entry.Valid:
		return credits.OutcomeAlreadyGranted, nil
	}
	return credits.OutcomeIdentityClaimed, nil
}

func freeOrgOf(ctx context.Context, tx *sql.Tx, userID string) (string, error) {
	var orgID string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM orgs WHERE owner_id = $1 AND UPPER(tier) = 'FREE' ORDER BY created_at, id LIMIT 1`, userID).Scan(&orgID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return orgID, err
}

type claimKey struct{ kind, value string }

func linkedClaimableIdentities(ctx context.Context, tx *sql.Tx, userID string) ([]claimKey, error) {
	rows, err := tx.QueryContext(ctx, `SELECT provider, subject FROM studio_identities WHERE user_id = $1 AND provider IN ('github', 'google') ORDER BY provider, subject`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []claimKey
	for rows.Next() {
		var key claimKey
		if err := rows.Scan(&key.kind, &key.value); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func identityAlreadyClaimed(ctx context.Context, tx *sql.Tx, userID string, identities []claimKey) (bool, error) {
	for _, identity := range identities {
		var holder string
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM credit_grant_claims WHERE claim_kind = $1 AND claim_value = $2`, identity.kind, identity.value).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil || holder != userID {
			return err == nil, err
		}
	}
	return false, nil
}

func recordRefusedGrant(ctx context.Context, tx *sql.Tx, userID, orgID string, now time.Time) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id, at) VALUES ('user', $1, $1, $2, $3) ON CONFLICT DO NOTHING`, userID, orgID, now.UTC())
	return err
}

// trialGrantParams is everything a trial grant writes: who gets it, under which rules, and the claims it takes.
type trialGrantParams struct {
	userID, orgID string
	rules         credits.Rules
	candidate     grantCandidate
	identities    []claimKey
	now           time.Time
}

func writeTrialGrant(ctx context.Context, tx *sql.Tx, grant trialGrantParams) (int64, error) {
	userID, orgID, rules, candidate, identities, now := grant.userID, grant.orgID, grant.rules, grant.candidate, grant.identities, grant.now
	if _, err := lockCreditAccount(ctx, tx, orgID, now); err != nil {
		return 0, err
	}
	expires := now.UTC().AddDate(0, 0, rules.TrialDays)
	entryID, err := insertCreditEntry(ctx, tx, newEntry{orgID: orgID, kind: credits.KindGrantTrial, amount: rules.TrialAmount,
		key: fmt.Sprintf(creditTrialKeyFormat, userID), actor: "system", reason: "sign-up credit",
		details: map[string]any{"termsVersion": candidate.acceptedVersion}, at: now})
	if err != nil {
		return 0, err
	}
	if err := insertCreditLot(ctx, tx, orgID, entryID, rules.TrialAmount, &expires, now); err != nil {
		return 0, err
	}
	if err := addToCreditBalance(ctx, tx, orgID, rules.TrialAmount, now); err != nil {
		return 0, err
	}
	claims := append([]claimKey{{"user", userID}}, identities...)
	for _, claim := range claims {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id, entry_id, terms_version, terms_accepted_at, at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			claim.kind, claim.value, userID, orgID, entryID, candidate.acceptedVersion, candidate.acceptedAt.UTC(), now.UTC()); err != nil {
			return 0, err
		}
	}
	return entryID, nil
}

// creditTrialEligible is who may be given the sign-up credit: a verified, active person in good standing with a free org.
const creditTrialEligible = `u.email_verified_at IS NOT NULL AND u.active
		   AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id)
		   AND EXISTS (SELECT 1 FROM orgs o WHERE o.owner_id = u.id AND UPPER(o.tier) = 'FREE')`

// PendingCreditTrialUsers are verified people with a free org who accepted the
// terms and hold no claim, oldest acceptance first.
func (s *Store) PendingCreditTrialUsers(ctx context.Context, termsVersion string, limit int) ([]string, error) {
	return s.userIDs(ctx,
		`SELECT t.user_id FROM credit_terms_acceptances t JOIN users u ON u.id = t.user_id
		 WHERE t.terms_version = $1 AND `+creditTrialEligible+`
		   AND NOT EXISTS (SELECT 1 FROM credit_grant_claims c WHERE c.claim_kind = 'user' AND c.claim_value = u.id)
		 ORDER BY t.accepted_at, t.user_id LIMIT $2`, termsVersion, limit)
}

func (s *Store) userIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

const creditTrialEligibleSQL = `SELECT EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND u.email_verified_at IS NOT NULL AND u.active
		   AND NOT EXISTS (SELECT 1 FROM abuse_suspensions a WHERE a.user_id = u.id)
		   AND EXISTS (SELECT 1 FROM orgs o WHERE o.owner_id = u.id AND UPPER(o.tier) = 'FREE'))`

// CreditTrialState is where the person stands: granted, refused or none, and whether a grant can come at all.
func (s *Store) CreditTrialState(ctx context.Context, userID string) (credits.TrialState, error) {
	var entry sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT entry_id FROM credit_grant_claims WHERE claim_kind = 'user' AND claim_value = $1`, userID).Scan(&entry)
	switch {
	case err == nil && entry.Valid:
		return credits.TrialState{State: "granted"}, nil
	case err == nil:
		return credits.TrialState{State: "refused"}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return credits.TrialState{}, err
	}
	var eligible bool
	if err := s.db.QueryRowContext(ctx, creditTrialEligibleSQL, userID).Scan(&eligible); err != nil {
		return credits.TrialState{}, err
	}
	return credits.TrialState{State: "none", Blocked: !eligible}, nil
}
