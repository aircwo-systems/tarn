package cognito

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Trigger sources for the user migration trigger.
const (
	migrateOnSignIn         = "UserMigration_Authentication"
	migrateOnForgotPassword = "UserMigration_ForgotPassword"
)

// migrateUser runs the pool's UserMigration trigger for a sign-in name that
// matches no user. On sign-in, password is the plaintext password the user
// gave and becomes the migrated user's password; on forgot password it is
// empty and the user is created in RESET_REQUIRED. It returns nil, nil when
// no trigger is configured or the trigger did not return the user.
//
// Callers must not hold s.mu: the trigger runs unlocked.
func (s *Service) migrateUser(p *pool, c *UserPoolClientType, login, password, source string, meta map[string]string) (*user, error) {
	s.mu.RLock()
	arn := p.lambdaConfig().UserMigration
	poolID := p.Config.Id
	s.mu.RUnlock()
	if arn == "" || login == "" || source == migrateOnSignIn && password == "" {
		return nil, nil
	}

	request := map[string]any{"validationData": map[string]string{}, "clientMetadata": clientMetadata(meta)}
	if source == migrateOnSignIn {
		request["password"] = password
	}
	resp, err := s.invoke(&triggerCall{
		name: "UserMigration", arn: arn, source: source, poolID: poolID,
		username: login, clientID: c.ClientId, request: request,
	})
	if err != nil {
		return nil, err
	}
	rawAttrs, _ := resp["userAttributes"].(map[string]any)
	if len(rawAttrs) == 0 {
		return nil, nil
	}

	attrs := make(map[string]string, len(rawAttrs)+1)
	for k, v := range rawAttrs {
		// Cognito assigns its own sub; username is not an attribute.
		if k == "sub" || k == "username" || strings.HasPrefix(k, "cognito:") {
			continue
		}
		switch v := v.(type) {
		case string:
			attrs[k] = v
		case nil:
		default:
			attrs[k] = fmt.Sprint(v)
		}
	}

	status := StatusConfirmed
	if source == migrateOnForgotPassword {
		// The reset code needs somewhere to go; a user without one would be
		// stuck in RESET_REQUIRED.
		if recoveryAttribute(&user{Attributes: attrs}) == "" {
			return nil, invalidParameter("Cannot reset password for the user as there is no registered/verified email or phone_number")
		}
		status = StatusResetRequired
	} else if fs, _ := resp["finalUserStatus"].(string); fs == StatusResetRequired {
		status = StatusResetRequired
	}

	sub := uuid.NewString()
	s.mu.RLock()
	username, err := p.resolveNewUsername(login, attrs, sub)
	if err == nil {
		list := make([]AttributeType, 0, len(attrs))
		for k, v := range attrs {
			list = append(list, AttributeType{Name: k, Value: v})
		}
		err = p.validateAttributes(list, false)
	}
	s.mu.RUnlock()
	if err != nil {
		return nil, newError("UserLambdaValidationException", "UserMigration failed with error %s", err.Error())
	}

	// bcrypt is slow: hash before taking the write lock.
	var creds credentials
	if password != "" && source == migrateOnSignIn {
		if creds, err = newCredentials(poolID, username, password); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// A concurrent request may have migrated the same user first.
	if existing := p.findUser(login); existing != nil {
		return existing, nil
	}
	if err := p.checkUsernameFree(username, attrs, true); err != nil {
		return nil, err
	}
	u := s.newUser(username, sub, attrs, status)
	if creds.hash != "" {
		p.applyCredentials(u, creds, false, s.now())
	}
	p.Users[p.userKey(username)] = u
	s.markDirty()
	return u, nil
}
