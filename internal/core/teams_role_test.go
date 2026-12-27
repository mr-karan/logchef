package core

import (
	"context"
	"errors"
	"testing"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/pkg/models"
)

// seedTeamWithMember creates a team and adds the given user with the given role,
// returning the team id. Fails the test on any error so call sites stay flat.
func seedTeamWithMember(t *testing.T, db *sqlite.DB, teamName, ownerEmail string, role models.TeamRole) (models.TeamID, models.UserID) {
	t.Helper()
	log := discardLogger()
	user := newTestUser(t, db, ownerEmail, ownerEmail)
	team, err := CreateTeam(context.Background(), db, log, teamName, "")
	if err != nil {
		t.Fatalf("CreateTeam(%q): %v", teamName, err)
	}
	if _, _, err := AddTeamMember(context.Background(), db, log, team.ID, user.ID, role, nil); err != nil {
		t.Fatalf("AddTeamMember(team=%d, user=%d, role=%s): %v", team.ID, user.ID, role, err)
	}
	return team.ID, user.ID
}

// IsAnyTeamAdmin must NOT count editors. This guards against accidental
// elevation if someone "fixes" IsAnyTeamAdmin to include editors, which would
// silently leak team-admin endpoints (membership management, source linking)
// to editors.
func TestIsAnyTeamAdminExcludesEditors(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	_, editorID := seedTeamWithMember(t, db, "editor-team", "editor@example.com", models.TeamRoleEditor)
	_, adminID := seedTeamWithMember(t, db, "admin-team", "admin@example.com", models.TeamRoleAdmin)

	editorIsAdmin, err := IsAnyTeamAdmin(ctx, db, editorID)
	if err != nil {
		t.Fatalf("IsAnyTeamAdmin(editor): %v", err)
	}
	if editorIsAdmin {
		t.Error("editor was reported as an admin — admin-only routes would leak")
	}

	adminIsAdmin, err := IsAnyTeamAdmin(ctx, db, adminID)
	if err != nil {
		t.Fatalf("IsAnyTeamAdmin(admin): %v", err)
	}
	if !adminIsAdmin {
		t.Error("admin was not recognized as an admin")
	}
}

// IsTeamAdmin must also remain strict: an editor in the team is not the admin
// of that team.
func TestIsTeamAdminStrict(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	ctx := context.Background()

	team, editorID := seedTeamWithMember(t, db, "team", "editor@example.com", models.TeamRoleEditor)

	got, err := IsTeamAdmin(ctx, db, team, editorID)
	if err != nil {
		t.Fatalf("IsTeamAdmin: %v", err)
	}
	if got {
		t.Error("editor was reported as team admin")
	}
}

// TestAddTeamMemberIsUpsertNotDuplicate pins the "AddTeamMember on an existing
// member updates their role instead of erroring or duplicating the row" rule.
func TestAddTeamMemberIsUpsertNotDuplicate(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	team, err := CreateTeam(ctx, db, log, "upsert-team", "")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	user := newTestUser(t, db, "upsert-member@example.com", "Member")

	if _, _, err := AddTeamMember(ctx, db, log, team.ID, user.ID, models.TeamRoleMember, nil); err != nil {
		t.Fatalf("AddTeamMember(initial): %v", err)
	}
	// Re-adding with a different role must update in place, not error or
	// create a second membership row.
	if _, _, err := AddTeamMember(ctx, db, log, team.ID, user.ID, models.TeamRoleAdmin, nil); err != nil {
		t.Fatalf("AddTeamMember(role change): %v", err)
	}

	members, err := ListTeamMembers(ctx, db, team.ID)
	if err != nil {
		t.Fatalf("ListTeamMembers: %v", err)
	}
	matches := 0
	for _, m := range members {
		if m.UserID == user.ID {
			matches++
			if m.Role != models.TeamRoleAdmin {
				t.Errorf("member role = %q, want admin", m.Role)
			}
		}
	}
	if matches != 1 {
		t.Errorf("expected exactly one membership row for user %d, found %d", user.ID, matches)
	}

	// Re-adding with the SAME role again is also a no-op, not an error.
	if _, _, err := AddTeamMember(ctx, db, log, team.ID, user.ID, models.TeamRoleAdmin, nil); err != nil {
		t.Errorf("AddTeamMember(same role again): %v", err)
	}
}

// TestAddTeamMemberValidation pins the guard rails: unknown team, unknown
// user, and an invalid role are all rejected before any DB write.
func TestAddTeamMemberValidation(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	team, err := CreateTeam(ctx, db, log, "validation-team", "")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	user := newTestUser(t, db, "validation-member@example.com", "Member")

	if _, _, err := AddTeamMember(ctx, db, log, models.TeamID(999999), user.ID, models.TeamRoleMember, nil); !errors.Is(err, ErrTeamNotFound) {
		t.Errorf("AddTeamMember(missing team) err = %v, want ErrTeamNotFound", err)
	}
	if _, _, err := AddTeamMember(ctx, db, log, team.ID, models.UserID(999999), models.TeamRoleMember, nil); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("AddTeamMember(missing user) err = %v, want ErrUserNotFound", err)
	}
	if _, _, err := AddTeamMember(ctx, db, log, team.ID, user.ID, models.TeamRole("owner"), nil); err == nil {
		t.Error("AddTeamMember(invalid role) should have failed")
	}
}

// TestRemoveTeamMemberNotAMemberIsNoOp pins the documented behavior: removing
// a user who was never a member of the team succeeds silently rather than
// erroring — callers shouldn't have to check membership first.
func TestRemoveTeamMemberNotAMemberIsNoOp(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	team, err := CreateTeam(ctx, db, log, "remove-noop-team", "")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	stranger := newTestUser(t, db, "remove-noop-stranger@example.com", "Stranger")

	if _, err := RemoveTeamMember(ctx, db, log, team.ID, stranger.ID, nil); err != nil {
		t.Errorf("RemoveTeamMember(never a member) err = %v, want nil", err)
	}
}

// TestRemoveTeamMemberRemovesMembership confirms the member actually leaves
// once removed (and IsTeamMember reflects it).
func TestRemoveTeamMemberRemovesMembership(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	team, userID := seedTeamWithMember(t, db, "remove-team", "remove-member@example.com", models.TeamRoleMember)

	if isMember, err := IsTeamMember(ctx, db, team, userID); err != nil || !isMember {
		t.Fatalf("precondition IsTeamMember = %v / %v, want true", isMember, err)
	}
	if _, err := RemoveTeamMember(ctx, db, log, team, userID, nil); err != nil {
		t.Fatalf("RemoveTeamMember: %v", err)
	}
	if isMember, err := IsTeamMember(ctx, db, team, userID); err != nil || isMember {
		t.Errorf("IsTeamMember after removal = %v / %v, want false", isMember, err)
	}
}

// TestCreateTeamDuplicateNameRejected pins the unique-team-name rule.
func TestCreateTeamDuplicateNameRejected(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	if _, err := CreateTeam(ctx, db, log, "dup-team", ""); err != nil {
		t.Fatalf("CreateTeam(first): %v", err)
	}
	if _, err := CreateTeam(ctx, db, log, "dup-team", "second description"); !errors.Is(err, ErrTeamAlreadyExists) {
		t.Errorf("CreateTeam(duplicate) err = %v, want ErrTeamAlreadyExists", err)
	}
}

// TestCreateTeamValidation pins the input validation on team creation.
func TestCreateTeamValidation(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	cases := []struct {
		name        string
		teamName    string
		description string
		wantErr     bool
	}{
		{"valid name", "Valid Team 1", "", false},
		{"empty name", "", "", true},
		{"too short", "A", "", true},
		{"too long", string(make([]byte, 51)), "", true},
		{"invalid characters", "bad/name!", "", true},
		{"description too long", "Another Team", string(make([]byte, 501)), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateTeam(ctx, db, log, tc.teamName, tc.description)
			if tc.wantErr && err == nil {
				t.Errorf("CreateTeam(%q) expected error, got nil", tc.teamName)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("CreateTeam(%q) unexpected error: %v", tc.teamName, err)
			}
		})
	}
}

// TestUpdateTeamNameConflict pins the rename-collision rule: renaming a team
// to another existing team's name is rejected, but renaming to its own
// current name (or a genuinely free name) succeeds.
func TestUpdateTeamNameConflict(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	teamA, err := CreateTeam(ctx, db, log, "team-alpha", "")
	if err != nil {
		t.Fatalf("CreateTeam(alpha): %v", err)
	}
	if _, err := CreateTeam(ctx, db, log, "team-beta", ""); err != nil {
		t.Fatalf("CreateTeam(beta): %v", err)
	}

	if _, _, err := UpdateTeam(ctx, db, log, teamA.ID, TeamUpdate{Name: new("team-beta")}, nil); !errors.Is(err, ErrTeamAlreadyExists) {
		t.Errorf("UpdateTeam(rename to existing) err = %v, want ErrTeamAlreadyExists", err)
	}

	if _, _, err := UpdateTeam(ctx, db, log, teamA.ID, TeamUpdate{Name: new("team-alpha-renamed")}, nil); err != nil {
		t.Errorf("UpdateTeam(rename to free name): %v", err)
	}
	updated, err := GetTeam(ctx, db, teamA.ID)
	if err != nil || updated.Name != "team-alpha-renamed" {
		t.Errorf("GetTeam after rename = %+v / %v", updated, err)
	}

	if _, _, err := UpdateTeam(ctx, db, log, models.TeamID(999999), TeamUpdate{Name: new("whatever")}, nil); !errors.Is(err, ErrTeamNotFound) {
		t.Errorf("UpdateTeam(missing team) err = %v, want ErrTeamNotFound", err)
	}
}

// TestTeamHasSourceAccessFollowsTheLink: the team-source check that the
// team source detail and saved query handlers make is true only while the
// source is linked to the team.
func TestTeamHasSourceAccessFollowsTheLink(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	team, _ := seedTeamWithMember(t, db, "access-team", "access-member@example.com", models.TeamRoleMember)
	src := newTestSource(t, db, "access-src")
	other := newTestSource(t, db, "access-other")

	if has, err := TeamHasSourceAccess(ctx, db, team, src.ID); err != nil || has {
		t.Fatalf("before the link: TeamHasSourceAccess = %v, %v; want false", has, err)
	}
	if _, err := AddTeamSource(ctx, db, log, access.SystemPrincipal(), team, src.ID, nil); err != nil {
		t.Fatalf("AddTeamSource: %v", err)
	}
	if has, err := TeamHasSourceAccess(ctx, db, team, src.ID); err != nil || !has {
		t.Errorf("linked source: TeamHasSourceAccess = %v, %v; want true", has, err)
	}
	if has, err := TeamHasSourceAccess(ctx, db, team, other.ID); err != nil || has {
		t.Errorf("unlinked source: TeamHasSourceAccess = %v, %v; want false", has, err)
	}
}

// TestListTeamsWithAccessToSourceIntersection pins the intersection logic:
// only teams that both (a) have the source linked and (b) the user belongs to
// are returned.
func TestListTeamsWithAccessToSourceIntersection(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	src := newTestSource(t, db, "intersection-src")

	linkedAndMember, userID := seedTeamWithMember(t, db, "linked-and-member", "intersection-user@example.com", models.TeamRoleMember)
	if _, err := AddTeamSource(ctx, db, log, access.SystemPrincipal(), linkedAndMember, src.ID, nil); err != nil {
		t.Fatalf("AddTeamSource(linkedAndMember): %v", err)
	}

	// Linked to the source, but the user is not a member of this team.
	linkedNotMember, err := CreateTeam(ctx, db, log, "linked-not-member", "")
	if err != nil {
		t.Fatalf("CreateTeam(linkedNotMember): %v", err)
	}
	if _, err := AddTeamSource(ctx, db, log, access.SystemPrincipal(), linkedNotMember.ID, src.ID, nil); err != nil {
		t.Fatalf("AddTeamSource(linkedNotMember): %v", err)
	}

	// The user is a member, but this team has no access to the source.
	memberNotLinked, err := CreateTeam(ctx, db, log, "member-not-linked", "")
	if err != nil {
		t.Fatalf("CreateTeam(memberNotLinked): %v", err)
	}
	if _, _, err := AddTeamMember(ctx, db, log, memberNotLinked.ID, userID, models.TeamRoleMember, nil); err != nil {
		t.Fatalf("AddTeamMember(memberNotLinked): %v", err)
	}

	accessible, err := ListTeamsWithAccessToSource(ctx, db, log, src.ID, userID)
	if err != nil {
		t.Fatalf("ListTeamsWithAccessToSource: %v", err)
	}
	if len(accessible) != 1 || accessible[0].ID != linkedAndMember {
		t.Errorf("ListTeamsWithAccessToSource = %+v, want exactly [team %d]", accessible, linkedAndMember)
	}
}

// A team admin must not be able to link a source they cannot already query:
// once linked, the source is readable by everyone on their team.
func TestAddTeamSourceRequiresSourceAccess(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	teamA, err := CreateTeam(ctx, db, log, "link-team-a", "")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	teamB, err := CreateTeam(ctx, db, log, "link-team-b", "")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	srcB := newTestSource(t, db, "link_src_b")
	if err := db.AddTeamSource(ctx, teamB.ID, srcB.ID); err != nil {
		t.Fatalf("AddTeamSource: %v", err)
	}

	teamAdmin := newTestUser(t, db, "link-team-admin@example.com", "Team Admin")
	if _, _, err := AddTeamMember(ctx, db, log, teamA.ID, teamAdmin.ID, models.TeamRoleAdmin, nil); err != nil {
		t.Fatalf("AddTeamMember: %v", err)
	}
	inBothTeams := newTestUser(t, db, "link-both-teams@example.com", "In Both Teams")
	if _, _, err := AddTeamMember(ctx, db, log, teamA.ID, inBothTeams.ID, models.TeamRoleAdmin, nil); err != nil {
		t.Fatalf("AddTeamMember: %v", err)
	}
	if _, _, err := AddTeamMember(ctx, db, log, teamB.ID, inBothTeams.ID, models.TeamRoleMember, nil); err != nil {
		t.Fatalf("AddTeamMember: %v", err)
	}
	globalAdmin := &models.User{Email: "link-global-admin@example.com", FullName: "Global Admin", Role: models.UserRoleAdmin, Status: models.UserStatusActive}
	if err := db.CreateUser(ctx, globalAdmin); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	for _, tc := range []struct {
		name    string
		p       access.Principal
		wantErr error
	}{
		{"team admin without access to the source", access.SessionPrincipal(teamAdmin), ErrSourceNotFound},
		{"global admin through OAuth", access.OAuthPrincipal(globalAdmin, 1, "client", []models.TokenScope{models.TokenScopeTeamsWrite}), ErrSourceNotFound},
		{"team admin who sees the source through another team", access.SessionPrincipal(inBothTeams), nil},
		{"global admin session", access.SessionPrincipal(globalAdmin), nil},
		{"system", access.SystemPrincipal(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.RemoveTeamSource(ctx, teamA.ID, srcB.ID); err != nil {
				t.Fatalf("RemoveTeamSource: %v", err)
			}
			_, err := AddTeamSource(ctx, db, log, tc.p, teamA.ID, srcB.ID, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("AddTeamSource error = %v, want %v", err, tc.wantErr)
			}
			linked, err := db.TeamHasSource(ctx, teamA.ID, srcB.ID)
			if err != nil {
				t.Fatalf("TeamHasSource: %v", err)
			}
			if linked != (tc.wantErr == nil) {
				t.Errorf("source linked = %v, want %v", linked, tc.wantErr == nil)
			}
		})
	}
}

func TestAuthorizeTeamMemberMutationServiceAccountGuard(t *testing.T) {
	t.Parallel()
	db := newTestDB(t)
	log := discardLogger()
	ctx := context.Background()

	admin := &models.User{Email: "sa-guard-admin@example.com", FullName: "Admin", Role: models.UserRoleAdmin, Status: models.UserStatusActive}
	if err := db.CreateUser(ctx, admin); err != nil {
		t.Fatalf("CreateUser(admin): %v", err)
	}
	human := newTestUser(t, db, "sa-guard-human@example.com", "Human")
	svc, err := CreateServiceAccount(ctx, db, log, "CI Bot")
	if err != nil {
		t.Fatalf("CreateServiceAccount: %v", err)
	}
	tok := &models.APIToken{Scopes: []models.TokenScope{models.TokenScopeAll}}

	for _, tc := range []struct {
		name    string
		p       access.Principal
		target  models.UserID
		wantErr error
	}{
		{"api token targeting service account", access.APITokenPrincipal(admin, tok), svc.ID, ErrServiceAccountSessionRequired},
		{"oauth targeting service account", access.OAuthPrincipal(admin, 1, "cli", []models.TokenScope{models.TokenScopeTeamsWrite}), svc.ID, ErrServiceAccountSessionRequired},
		{"api token targeting human", access.APITokenPrincipal(admin, tok), human.ID, nil},
		{"api token targeting missing user", access.APITokenPrincipal(admin, tok), models.UserID(999999), nil},
		{"session targeting service account", access.SessionPrincipal(admin), svc.ID, nil},
		{"system targeting service account", access.SystemPrincipal(), svc.ID, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := AuthorizeTeamMemberMutation(ctx, db, tc.p, tc.target)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("AuthorizeTeamMemberMutation = %v, want %v", err, tc.wantErr)
			}
		})
	}
}
