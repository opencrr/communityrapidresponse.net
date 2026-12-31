package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// restrictedTiers are the tiers whose items are encrypted to their audience.
var restrictedTiers = []models.AccessTier{
	models.AccessTierMember,
	models.AccessTierTrusted,
	models.AccessTierAdminOnly,
	models.AccessTierResident,
}

// accountEligibleSQL holds when the users row aliased by the column userCol exists, is not
// blocked, not soft-deleted and not a superuser.
func accountEligibleSQL(userCol string, locking bool) string {
	return "EXISTS (SELECT 1 FROM users au WHERE au.id = " + userCol +
		" AND au.is_blocked = FALSE AND au.deleted_at IS NULL AND au.is_superuser = FALSE" + lockClause(locking) + ")"
}

// accessPredicateSQL builds AccessPredicateSQL. Every SELECT of the fragment carries a locking
// clause when locking is true.
func accessPredicateSQL(tier models.AccessTier, groupCol, userCol string, locking bool) (string, error) {
	var extra string
	switch tier {
	case models.AccessTierMember:
		extra = ""
	case models.AccessTierTrusted:
		extra = " AND (gm.trust_level = 'trusted' OR gm.is_admin = TRUE)"
	case models.AccessTierAdminOnly:
		extra = " AND gm.is_admin = TRUE"
	case models.AccessTierResident:
		extra = " AND " + residentTierPredicate(locking)
	case models.AccessTierOpen:
		return "", fmt.Errorf("open tier has no access predicate (not encrypted)")
	default:
		return "", fmt.Errorf("unknown access tier: %s", tier)
	}
	return "(EXISTS (SELECT 1 FROM group_members gm WHERE gm.group_id = " + groupCol +
		" AND gm.user_id = " + userCol +
		" AND " + accountEligibleSQL("gm.user_id", locking) +
		" AND " + notBannedPredicateSQL(locking) + extra + lockClause(locking) + "))", nil
}

// AccessPredicateSQL returns a parenthesised SQL condition that is true when the person in userCol
// meets the restricted tier for the group in groupCol: an eligible account (not blocked, not deleted,
// not a superuser) that is a member of the group with no ban, and meets the tier's own rule. It
// returns an error for the open tier, which has no predicate, and for an unknown tier.
func AccessPredicateSQL(tier models.AccessTier, groupCol, userCol string) (string, error) {
	return accessPredicateSQL(tier, groupCol, userCol, false)
}

// AccessPredicateSQLLocking is AccessPredicateSQL with LOCK IN SHARE MODE in every SELECT.
func AccessPredicateSQLLocking(tier models.AccessTier, groupCol, userCol string) (string, error) {
	return accessPredicateSQL(tier, groupCol, userCol, true)
}

func connectionAudienceSQL(level string, connectionCol, userCol string, locking bool) (string, error) {
	var extra string
	switch models.ConnectionAccessLevel(level) {
	case models.ConnectionAccessLevelAdminOnly:
		extra = " AND gm.is_admin = TRUE"
	case models.ConnectionAccessLevelAllMembers:
	default:
		return "", fmt.Errorf("unknown connection access level: %s", level)
	}
	return "(EXISTS (SELECT 1 FROM connection_members cm JOIN group_members gm ON gm.group_id = cm.group_id" +
		" WHERE cm.connection_id = " + connectionCol +
		" AND gm.user_id = " + userCol +
		" AND " + accountEligibleSQL("gm.user_id", locking) +
		" AND " + notBannedPredicateSQL(locking) + extra + lockClause(locking) + "))", nil
}

// ConnectionAudienceSQL returns a SQL condition that is true when the person in userCol is in the
// audience of the connection in connectionCol: for admin_only an eligible account that is an admin,
// not banned, of any group in the connection; for all_members one that is a member, not banned, of
// any group in it. A ban by one group removes only the access gained through that group.
func ConnectionAudienceSQL(level string, connectionCol, userCol string) (string, error) {
	return connectionAudienceSQL(level, connectionCol, userCol, false)
}

// ConnectionAudienceSQLLocking is ConnectionAudienceSQL with LOCK IN SHARE MODE in every SELECT.
func ConnectionAudienceSQLLocking(level string, connectionCol, userCol string) (string, error) {
	return connectionAudienceSQL(level, connectionCol, userCol, true)
}

func secretRecipientSQL(secretCol, userCol string, locking bool) string {
	lc := lockClause(locking)
	var branches []string
	type owner struct{ table, alias, fk string }
	for _, o := range []owner{
		{"signal_groups", "sgr", "signal_group_id"},
		{"meshtastic_channels", "mcr", "meshtastic_channel_id"},
	} {
		for _, tier := range restrictedTiers {
			pred, err := accessPredicateSQL(tier, o.alias+".owner_group_id", userCol, locking)
			if err != nil {
				panic(err) // restrictedTiers holds only valid tiers
			}
			branches = append(branches, "EXISTS (SELECT 1 FROM encrypted_secrets esr JOIN "+o.table+" "+o.alias+
				" ON "+o.alias+".id = esr."+o.fk+" WHERE esr.id = "+secretCol+
				" AND "+o.alias+".access_tier = '"+string(tier)+"' AND "+o.alias+".owner_group_id IS NOT NULL AND "+pred+lc+")")
		}
	}
	for _, level := range []struct {
		cond  string
		level models.ConnectionAccessLevel
	}{
		{"sgr.access_tier = 'admin_only'", models.ConnectionAccessLevelAdminOnly},
		{"sgr.access_tier <> 'admin_only'", models.ConnectionAccessLevelAllMembers},
	} {
		aud, err := connectionAudienceSQL(string(level.level), "sgr.connection_id", userCol, locking)
		if err != nil {
			panic(err)
		}
		branches = append(branches, "EXISTS (SELECT 1 FROM encrypted_secrets esr JOIN signal_groups sgr ON sgr.id = esr.signal_group_id"+
			" WHERE esr.id = "+secretCol+" AND sgr.owner_group_id IS NULL AND sgr.connection_id IS NOT NULL AND "+level.cond+
			" AND "+aud+lc+")")
	}
	return "(" + strings.Join(branches, " OR ") + ")"
}

// SecretRecipientSQL returns a SQL condition that is true when the person in userCol may hold a key
// to the secret in secretCol: the secret's chat or channel has an owner group and the person meets
// that item's tier there, or the secret's chat belongs to a connection and the person is in its
// audience (admin_only for an admin_only chat, all_members otherwise). It is false for a secret of a
// region, school or district chat or channel. Each branch repeats the columns, so a "?" passed as
// userCol or secretCol is bound once per occurrence.
func SecretRecipientSQL(secretCol, userCol string) string {
	return secretRecipientSQL(secretCol, userCol, false)
}

// SecretRecipientSQLLocking is SecretRecipientSQL with LOCK IN SHARE MODE in every SELECT.
func SecretRecipientSQLLocking(secretCol, userCol string) string {
	return secretRecipientSQL(secretCol, userCol, true)
}

// AccessFacts are a person's results of the access predicates for one group.
type AccessFacts struct {
	AccountEligible  bool
	Member           bool
	Trusted          bool
	Admin            bool
	VerifiedResident bool
}

// Meets reports whether the facts satisfy the tier. The open tier is always met.
func (f AccessFacts) Meets(tier models.AccessTier) bool {
	switch tier {
	case models.AccessTierOpen:
		return true
	case models.AccessTierMember:
		return f.Member
	case models.AccessTierTrusted:
		return f.Trusted
	case models.AccessTierAdminOnly:
		return f.Admin
	case models.AccessTierResident:
		return f.VerifiedResident
	default:
		return false
	}
}

func accessFactsQuery(locking bool) (string, error) {
	const col = "? COLLATE utf8mb4_unicode_ci"
	// The account check has no group; the tier predicates all start with the eligible account.
	parts := []string{accountEligibleSQL(col, locking)}
	for _, tier := range []models.AccessTier{models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly, models.AccessTierResident} {
		pred, err := accessPredicateSQL(tier, col, col, locking)
		if err != nil {
			return "", err
		}
		parts = append(parts, pred)
	}
	return "SELECT " + strings.Join(parts, ", "), nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func accessFacts(ctx context.Context, q queryRower, groupID, userID string, locking bool) (AccessFacts, error) {
	query, err := accessFactsQuery(locking)
	if err != nil {
		return AccessFacts{}, err
	}
	// Argument order follows the placeholders: the account check has only the user; each
	// predicate has the group first, then the user, and the resident one repeats nothing more.
	args := []any{userID}
	for range 4 {
		args = append(args, groupID, userID)
	}
	var f AccessFacts
	if err := q.QueryRowContext(ctx, query, args...).Scan(&f.AccountEligible, &f.Member, &f.Trusted, &f.Admin, &f.VerifiedResident); err != nil {
		return AccessFacts{}, err
	}
	return f, nil
}

// AccessFacts returns the person's access results for the group, from one query built with
// AccessPredicateSQL. A non-member or unknown user gets all false.
func (r *GroupRepository) AccessFacts(ctx context.Context, groupID, userID string) (AccessFacts, error) {
	return accessFacts(ctx, r.db, groupID, userID, false)
}

// AccessFactsTx is AccessFacts with LOCK IN SHARE MODE in every SELECT, inside a transaction.
func (r *GroupRepository) AccessFactsTx(ctx context.Context, tx *sql.Tx, groupID, userID string) (AccessFacts, error) {
	return accessFacts(ctx, tx, groupID, userID, true)
}
