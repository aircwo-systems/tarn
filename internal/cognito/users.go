package cognito

import (
	"cmp"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
)

var (
	phonePattern         = regexp.MustCompile(`^\+\d{4,15}$`)
	filterPattern        = regexp.MustCompile(`^\s*"?([\w:]+)"?\s*(\^?=)\s*"((?:[^"\\]|\\.)*)"\s*$`)
	filterableAttributes = []string{
		"username", "email", "phone_number", "name", "given_name", "family_name",
		"preferred_username", "cognito:user_status", "status", "sub",
	}
)

func (p *pool) userKey(username string) string {
	if p.caseSensitive() {
		return username
	}
	return strings.ToLower(username)
}

func (p *pool) findUser(login string) *user {
	if login == "" {
		return nil
	}
	if u := p.Users[p.userKey(login)]; u != nil {
		return u
	}
	match := func(attrs []string, verifiedOnly bool) *user {
		for _, attr := range attrs {
			for _, u := range p.Users {
				if v := u.Attributes[attr]; v != "" && strings.EqualFold(v, login) &&
					(!verifiedOnly || attr == "preferred_username" || u.Attributes[attr+"_verified"] == "true") {
					return u
				}
			}
		}
		return nil
	}
	return cmp.Or(match(p.Config.UsernameAttributes, false), match(p.Config.AliasAttributes, true))
}

func (p *pool) mustFindUser(login string) (*user, error) {
	if u := p.findUser(login); u != nil {
		return u, nil
	}
	return nil, errUserNotFound
}

func (p *pool) resolveNewUsername(login string, attrs map[string]string, sub string) (string, error) {
	if len(p.Config.UsernameAttributes) == 0 {
		if strings.TrimSpace(login) == "" {
			return "", invalidParameter("Username is required.")
		}
		return login, nil
	}
	switch {
	case slices.Contains(p.Config.UsernameAttributes, "email") && strings.Contains(login, "@"):
		attrs["email"] = login
	case slices.Contains(p.Config.UsernameAttributes, "phone_number") && strings.HasPrefix(login, "+"):
		attrs["phone_number"] = login
	default:
		return "", invalidParameter("Username should be either an email or a phone number.")
	}
	return sub, nil
}

func (p *pool) checkUsernameFree(username string, attrs map[string]string, admin bool) error {
	if p.Users[p.userKey(username)] != nil {
		if admin {
			return newError("UsernameExistsException", "User account already exists")
		}
		return newError("UsernameExistsException", "User already exists")
	}
	for _, attr := range p.Config.UsernameAttributes {
		if v := attrs[attr]; v != "" && p.findUser(v) != nil {
			return newError("UsernameExistsException", "An account with the given %s already exists.", attr)
		}
	}
	return nil
}

func (p *pool) validateAttributes(attrs []AttributeType, required bool) error {
	seen := make(map[string]bool, len(attrs))
	for _, a := range attrs {
		seen[a.Name] = true
		switch {
		case p.schemaAttribute(a.Name) == nil:
			return invalidParameter("Attributes did not conform to the schema: %s: Attribute does not exist in the schema.", a.Name)
		case a.Name == "sub":
			return invalidParameter("Cannot modify an immutable attribute: sub")
		case a.Name == "email" && !strings.Contains(a.Value, "@"):
			return invalidParameter("Invalid email address format.")
		case a.Name == "phone_number" && !phonePattern.MatchString(a.Value):
			return invalidParameter("Invalid phone number format.")
		case (a.Name == "email_verified" || a.Name == "phone_number_verified") && a.Value != "true" && a.Value != "false":
			return invalidParameter("Invalid value for %s.", a.Name)
		}
	}
	if required {
		for _, sa := range p.Config.SchemaAttributes {
			if sa.Required && sa.Name != "sub" && !seen[sa.Name] {
				return invalidParameter("Attributes did not conform to the schema: %s: The attribute %s is required", sa.Name, sa.Name)
			}
		}
	}
	return nil
}

func checkWritable(c *UserPoolClientType, attrs []AttributeType) error {
	if c == nil || len(c.WriteAttributes) == 0 {
		return nil
	}
	for _, a := range attrs {
		if !slices.Contains(c.WriteAttributes, a.Name) {
			return notAuthorized("A client attempted to write unauthorized attribute")
		}
	}
	return nil
}

func (s *Service) newUser(username, sub string, attrs map[string]string, status string) *user {
	now := s.now()
	attrs["sub"] = sub
	return &user{Username: username, Sub: sub, Attributes: attrs, Status: status, Enabled: true, Created: now, Modified: now}
}

func attrMap(attrs []AttributeType) map[string]string {
	m := make(map[string]string, len(attrs)+1)
	for _, a := range attrs {
		m[a.Name] = a.Value
	}
	return m
}

func mapToAttrs(m map[string]string) []AttributeType {
	out := make([]AttributeType, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, AttributeType{k, m[k]})
	}
	return out
}

func (u *user) attributeList(names []string) []AttributeType {
	keys := sortedKeys(u.Attributes)
	sort.SliceStable(keys, func(i, j int) bool { return keys[i] == "sub" && keys[j] != "sub" })
	out := make([]AttributeType, 0, len(keys))
	for _, k := range keys {
		if len(names) == 0 || slices.Contains(names, k) {
			out = append(out, AttributeType{k, u.Attributes[k]})
		}
	}
	return out
}

func (u *user) userType(names []string) UserType {
	return UserType{u.Username, u.Status, u.attributeList(names), EpochTime(u.Created), EpochTime(u.Modified), u.Enabled}
}

func (u *user) applyAttributes(attrs []AttributeType) (changed []string) {
	set := attrMap(attrs)
	for _, a := range attrs {
		if u.Attributes[a.Name] == a.Value {
			continue
		}
		u.Attributes[a.Name] = a.Value
		if a.Name == "email" || a.Name == "phone_number" {
			changed = append(changed, a.Name)
			if _, ok := set[a.Name+"_verified"]; !ok && u.Attributes[a.Name+"_verified"] == "true" {
				u.Attributes[a.Name+"_verified"] = "false"
			}
		}
	}
	return changed
}

func (p *pool) deleteUser(u *user) {
	for _, sess := range u.Sessions {
		delete(p.refresh, sess.RefreshHash)
	}
	delete(p.Users, p.userKey(u.Username))
}

func recoveryAttribute(u *user) string {
	for _, attr := range []string{"email", "phone_number"} {
		if u.Attributes[attr] != "" && u.Attributes[attr+"_verified"] == "true" {
			return attr
		}
	}
	return ""
}

// --- Admin user operations ---

func (s *Service) AdminCreateUser(in *AdminCreateUserInput) (*AdminCreateUserOutput, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (*AdminCreateUserOutput, error) {
		if in.MessageAction == "RESEND" {
			u, err := p.mustFindUser(in.Username)
			if err != nil {
				return nil, err
			}
			if u.Status != StatusForceChangePassword {
				return nil, newError("UnsupportedUserStateException", "Resend not possible. %s status is not FORCE_CHANGE_PASSWORD", u.Username)
			}
			if err := s.setTemporaryPassword(p, u, in.TemporaryPassword, in.MessageAction, in.ClientMetadata); err != nil {
				return nil, err
			}
			return &AdminCreateUserOutput{u.userType(nil)}, nil
		}
		if err := p.validateAttributes(in.UserAttributes, false); err != nil {
			return nil, err
		}
		if in.TemporaryPassword != "" {
			if err := checkPasswordPolicy(p.passwordPolicy(), in.TemporaryPassword); err != nil {
				return nil, err
			}
		}
		sub, attrs := uuid.NewString(), attrMap(in.UserAttributes)
		username, err := p.resolveNewUsername(in.Username, attrs, sub)
		if err != nil {
			return nil, err
		}
		if err := p.checkUsernameFree(username, attrs, true); err != nil {
			return nil, err
		}
		passwordless, err := p.passwordlessSignUp(in.TemporaryPassword, attrs)
		if err != nil {
			return nil, err
		}
		status := StatusForceChangePassword
		if passwordless {
			if err := p.validateAttributes(mapToAttrs(attrs), true); err != nil {
				return nil, err
			}
			status = StatusConfirmed
		}
		u := s.newUser(username, sub, attrs, status)
		if !passwordless {
			if err := s.setTemporaryPassword(p, u, in.TemporaryPassword, in.MessageAction, in.ClientMetadata); err != nil {
				return nil, err
			}
		}
		p.Users[p.userKey(username)] = u
		s.markDirty()
		return &AdminCreateUserOutput{u.userType(nil)}, nil
	})
}

func (s *Service) setTemporaryPassword(p *pool, u *user, pw, messageAction string, meta map[string]string) error {
	if pw == "" {
		pw = generateTemporaryPassword(p.passwordPolicy())
	}
	if err := p.setPassword(u, pw, true, s.now()); err != nil {
		return err
	}
	if messageAction != "SUPPRESS" {
		attr := "email"
		if u.Attributes["email"] == "" {
			attr = "phone_number"
		}
		s.storeCode(p, u, purposeInvite, attr, pw, u.TempExpires.Sub(s.now()))
		s.sendCustom(p, u, attr, pw, codeEvent{"AdminCreateUser", "", meta})
	}
	return nil
}

func (s *Service) AdminGetUser(in *AdminUserInput) (*AdminGetUserOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, u, err := s.adminUser(in.UserPoolId, in.Username)
	if err != nil {
		return nil, err
	}
	return &AdminGetUserOutput{
		u.Username, u.Status, u.attributeList(nil), EpochTime(u.Created), EpochTime(u.Modified),
		u.Enabled, u.mfaSettingList(), u.mfa().Preferred,
	}, nil
}

func (s *Service) AdminUpdateUserAttributes(in *AdminUpdateUserAttributesInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error {
		if err := p.validateAttributes(in.UserAttributes, false); err != nil {
			return err
		}
		u.applyAttributes(in.UserAttributes)
		return nil
	})
}

func (s *Service) AdminDeleteUserAttributes(in *AdminDeleteUserAttributesInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error {
		for _, name := range in.UserAttributeNames {
			if sa := p.schemaAttribute(name); sa != nil && sa.Required {
				return invalidParameter("Cannot delete a required attribute: %s", name)
			}
		}
		for _, name := range in.UserAttributeNames {
			delete(u.Attributes, name)
		}
		return nil
	})
}

func (s *Service) AdminSetUserPassword(in *AdminSetUserPasswordInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error {
		if err := checkPasswordPolicy(p.passwordPolicy(), in.Password); err != nil {
			return err
		}
		if err := p.setPassword(u, in.Password, !in.Permanent, s.now()); err != nil {
			return err
		}
		u.Status = StatusForceChangePassword
		if in.Permanent {
			u.Status = StatusConfirmed
		}
		delete(u.Codes, purposeInvite)
		return nil
	})
}

func (s *Service) AdminEnableUser(in *AdminUserInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(_ *pool, u *user) error { u.Enabled = true; return nil })
}
func (s *Service) AdminDisableUser(in *AdminUserInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error { u.Enabled = false; p.revokeSessions(u, ""); return nil })
}
func (s *Service) AdminDeleteUser(in *AdminUserInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, false, func(p *pool, u *user) error { p.deleteUser(u); return nil })
}
func (s *Service) AdminUserGlobalSignOut(in *AdminUserInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, false, func(p *pool, u *user) error { p.revokeSessions(u, ""); return nil })
}

func (s *Service) AdminConfirmSignUp(in *AdminConfirmSignUpInput) (struct{}, error) {
	var call *triggerCall
	if _, err := s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error {
		if u.Status != StatusUnconfirmed {
			return notAuthorized("User cannot be confirmed. Current status is %s", u.Status)
		}
		u.Status = StatusConfirmed
		delete(u.Codes, purposeSignUp)
		call = postConfirmationCall(p, u, "PostConfirmation_ConfirmSignUp", "", in.ClientMetadata)
		return nil
	}); err != nil {
		return struct{}{}, err
	}
	_, err := s.invoke(call)
	return struct{}{}, err
}

func (s *Service) AdminResetUserPassword(in *AdminResetUserPasswordInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, true, func(p *pool, u *user) error {
		attr := recoveryAttribute(u)
		if attr == "" {
			return invalidParameter("Cannot reset password for the user as there is no registered/verified email or phone_number")
		}
		u.Status = StatusResetRequired
		p.revokeSessions(u, "")
		s.issueCode(p, u, purposeReset, attr, codeEvent{"ForgotPassword", "", in.ClientMetadata})
		return nil
	})
}

func (s *Service) AdminListUserAuthEvents(in *AdminUserInput) (*AdminListUserAuthEventsOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if _, _, err := s.adminUser(in.UserPoolId, in.Username); err != nil {
		return nil, err
	}
	return &AdminListUserAuthEventsOutput{[]any{}}, nil
}

// --- ListUsers & Groups ---

func userFilter(expr string) (func(*user) bool, error) {
	if strings.TrimSpace(expr) == "" {
		return func(*user) bool { return true }, nil
	}
	m := filterPattern.FindStringSubmatch(expr)
	if m == nil {
		return nil, invalidParameter("Error while parsing filter.")
	}
	attr, op, want := m[1], m[2], strings.ReplaceAll(m[3], `\"`, `"`)
	if !slices.Contains(filterableAttributes, attr) {
		return nil, invalidParameter("Invalid search attribute: %s", attr)
	}
	return func(u *user) bool {
		v := u.Attributes[attr]
		switch attr {
		case "username":
			v = u.Username
		case "cognito:user_status":
			v = u.Status
		case "status":
			v = "Disabled"
			if u.Enabled {
				v = "Enabled"
			}
		}
		if op == "^=" {
			return strings.HasPrefix(strings.ToLower(v), strings.ToLower(want))
		}
		return strings.EqualFold(v, want)
	}, nil
}

func filterPageUsers(p *pool, match func(*user) bool, attrs []string, limit int, token string) ([]UserType, string, error) {
	var keys []string
	for _, k := range sortedKeys(p.Users) {
		if match(p.Users[k]) {
			keys = append(keys, k)
		}
	}
	page, next, err := paginate(keys, limit, token, 60)
	if err != nil {
		return nil, "", err
	}
	users := make([]UserType, 0, len(page))
	for _, k := range page {
		users = append(users, p.Users[k].userType(attrs))
	}
	return users, next, nil
}

func (s *Service) ListUsers(in *ListUsersInput) (*ListUsersOutput, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*ListUsersOutput, error) {
		match, err := userFilter(in.Filter)
		if err != nil {
			return nil, err
		}
		users, next, err := filterPageUsers(p, match, in.AttributesToGet, in.Limit, in.PaginationToken)
		if err != nil {
			return nil, err
		}
		return &ListUsersOutput{users, next}, nil
	})
}

func withGroup[T any](s *Service, poolID, name string, write bool, fn func(*pool, *GroupType) (T, error)) (T, error) {
	return withPool(s, poolID, write, func(p *pool) (T, error) {
		g, ok := p.Groups[name]
		if !ok {
			var zero T
			return zero, errGroupNotFound
		}
		out, err := fn(p, g)
		if err == nil && write {
			s.markDirty()
		}
		return out, err
	})
}

func (s *Service) CreateGroup(in *GroupInput) (*GroupOutput, error) {
	return withPool(s, in.UserPoolId, true, func(p *pool) (*GroupOutput, error) {
		if in.GroupName == "" {
			return nil, invalidParameter("GroupName is required.")
		}
		if _, ok := p.Groups[in.GroupName]; ok {
			return nil, newError("GroupExistsException", "A group with the name %s already exists.", in.GroupName)
		}
		now := EpochTime(s.now())
		g := &GroupType{in.GroupName, in.UserPoolId, in.Description, in.RoleArn, in.Precedence, now, now}
		p.Groups[in.GroupName] = g
		s.markDirty()
		return &GroupOutput{*g}, nil
	})
}

func (s *Service) GetGroup(in *GroupInput) (*GroupOutput, error) {
	return withGroup(s, in.UserPoolId, in.GroupName, false, func(_ *pool, g *GroupType) (*GroupOutput, error) { return &GroupOutput{*g}, nil })
}

func (s *Service) UpdateGroup(in *GroupInput) (*GroupOutput, error) {
	return withGroup(s, in.UserPoolId, in.GroupName, true, func(_ *pool, g *GroupType) (*GroupOutput, error) {
		g.Description, g.RoleArn, g.Precedence = cmp.Or(in.Description, g.Description), cmp.Or(in.RoleArn, g.RoleArn), cmp.Or(in.Precedence, g.Precedence)
		g.LastModifiedDate = EpochTime(s.now())
		return &GroupOutput{*g}, nil
	})
}

func (s *Service) DeleteGroup(in *GroupInput) (struct{}, error) {
	return withGroup(s, in.UserPoolId, in.GroupName, true, func(p *pool, _ *GroupType) (struct{}, error) {
		delete(p.Groups, in.GroupName)
		for _, u := range p.Users {
			u.Groups = slices.DeleteFunc(u.Groups, func(g string) bool { return g == in.GroupName })
		}
		return struct{}{}, nil
	})
}

func listGroups(p *pool, names []string, limit int, token string) (*ListGroupsOutput, error) {
	page, next, err := paginate(names, limit, token, 60)
	if err != nil {
		return nil, err
	}
	out := &ListGroupsOutput{[]GroupType{}, next}
	for _, n := range page {
		if g := p.Groups[n]; g != nil {
			out.Groups = append(out.Groups, *g)
		}
	}
	return out, nil
}

func (s *Service) ListGroups(in *ListGroupsInput) (*ListGroupsOutput, error) {
	return withPool(s, in.UserPoolId, false, func(p *pool) (*ListGroupsOutput, error) {
		return listGroups(p, sortedKeys(p.Groups), in.Limit, in.NextToken)
	})
}

func (s *Service) AdminAddUserToGroup(in *UserGroupInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, false, func(p *pool, u *user) error {
		if _, ok := p.Groups[in.GroupName]; !ok {
			return errGroupNotFound
		}
		if !slices.Contains(u.Groups, in.GroupName) {
			u.Groups = append(u.Groups, in.GroupName)
			sort.Strings(u.Groups)
		}
		return nil
	})
}

func (s *Service) AdminRemoveUserFromGroup(in *UserGroupInput) (struct{}, error) {
	return s.mutateAdminUser(in.UserPoolId, in.Username, false, func(p *pool, u *user) error {
		if _, ok := p.Groups[in.GroupName]; !ok {
			return errGroupNotFound
		}
		u.Groups = slices.DeleteFunc(u.Groups, func(g string) bool { return g == in.GroupName })
		return nil
	})
}

func (s *Service) AdminListGroupsForUser(in *ListGroupsInput) (*ListGroupsOutput, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, u, err := s.adminUser(in.UserPoolId, in.Username)
	if err != nil {
		return nil, err
	}
	return listGroups(p, slices.Sorted(slices.Values(u.Groups)), in.Limit, in.NextToken)
}

func (s *Service) ListUsersInGroup(in *ListUsersInGroupInput) (*ListUsersInGroupOutput, error) {
	return withGroup(s, in.UserPoolId, in.GroupName, false, func(p *pool, _ *GroupType) (*ListUsersInGroupOutput, error) {
		users, next, err := filterPageUsers(p, func(u *user) bool { return slices.Contains(u.Groups, in.GroupName) }, nil, in.Limit, in.NextToken)
		if err != nil {
			return nil, err
		}
		return &ListUsersInGroupOutput{users, next}, nil
	})
}
