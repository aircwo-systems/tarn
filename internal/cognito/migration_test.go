package cognito

import (
	"encoding/json"
	"errors"
	"testing"
)

const arnMigrate = "arn:aws:lambda:us-east-1:000000000000:function:user-migration"

func migrationFixture(t *testing.T, mutate func(*CreateUserPoolInput, *CreateUserPoolClientInput)) (*fixture, *fakeLambdas) {
	t.Helper()
	f := newFixture(t, func(p *CreateUserPoolInput, c *CreateUserPoolClientInput) {
		p.LambdaConfig = json.RawMessage(`{"UserMigration":"` + arnMigrate + `","PreTokenGeneration":"` + arnPreToken + `"}`)
		p.Schema = []schemaAttributeInput{{Name: "legacy_id", AttributeDataType: "String"}}
		if mutate != nil {
			mutate(p, c)
		}
	})
	fl := &fakeLambdas{handlers: map[string]func(map[string]any) error{}}
	f.svc.SetTriggerInvoker(fl.invoke)
	return f, fl
}

// legacyUsers answers the migration trigger from a fixed user table, as a
// trigger backed by an old user store does.
func legacyUsers(passwords map[string]string, status string) func(map[string]any) error {
	return func(e map[string]any) error {
		name, _ := e["userName"].(string)
		pw, ok := passwords[name]
		if !ok {
			return errors.New("User not found")
		}
		req := e["request"].(map[string]any)
		if e["triggerSource"] == migrateOnSignIn && req["password"] != pw {
			return errors.New("Bad password")
		}
		resp := map[string]any{
			"userAttributes": map[string]any{
				"email": name + "@example.com", "email_verified": "true",
				"sub": "legacy-sub", "custom:legacy_id": "42",
			},
			"messageAction": "SUPPRESS",
		}
		if status != "" {
			resp["finalUserStatus"] = status
		}
		e["response"] = resp
		return nil
	}
}

func TestUserMigrationOnSignIn(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = legacyUsers(map[string]string{"ana": testPassword}, "")

	out := must[*AuthOutput](t)(f.passwordAuth(t, "ana", testPassword))
	if out.AuthenticationResult == nil {
		t.Fatalf("no tokens: %+v", out)
	}
	if got := fl.sources(); len(got) != 2 || got[0] != migrateOnSignIn || got[1] != "TokenGeneration_Authentication" {
		t.Fatalf("trigger sources %v", got)
	}
	fl.mu.Lock()
	ev := fl.events[0]
	fl.mu.Unlock()
	req := ev["request"].(map[string]any)
	if ev["userName"] != "ana" || req["password"] != testPassword || req["validationData"] == nil || req["clientMetadata"] == nil {
		t.Fatalf("migration event %v", ev)
	}

	u := must[*AdminGetUserOutput](t)(f.svc.AdminGetUser(&AdminUserInput{UserPoolId: f.poolID, Username: "ana"}))
	if u.UserStatus != StatusConfirmed {
		t.Fatalf("status %s", u.UserStatus)
	}
	attrs := map[string]string{}
	for _, a := range u.UserAttributes {
		attrs[a.Name] = a.Value
	}
	if attrs["sub"] == "legacy-sub" || attrs["sub"] == "" || attrs["email"] != "ana@example.com" || attrs["custom:legacy_id"] != "42" {
		t.Fatalf("attributes %v", attrs)
	}

	// The second sign-in uses the migrated user; the trigger does not run.
	must[*AuthOutput](t)(f.passwordAuth(t, "ana", testPassword))
	for _, src := range fl.sources()[2:] {
		if src == migrateOnSignIn {
			t.Fatal("migration trigger ran for an existing user")
		}
	}
	// SRP works with the migrated password too.
	must[*AuthOutput](t)(f.srpSignIn(t, "ana", testPassword))
}

func TestUserMigrationFailures(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = legacyUsers(map[string]string{"ben": testPassword}, "")

	_, err := f.passwordAuth(t, "ben", "Wrong-password-1")
	if err == nil || err.Error() != "UserLambdaValidationException: UserMigration failed with error Bad password." {
		t.Fatalf("got %v", err)
	}
	if _, err := f.svc.AdminGetUser(&AdminUserInput{UserPoolId: f.poolID, Username: "ben"}); err == nil {
		t.Fatal("user created despite migration failure")
	}

	// A trigger that returns no attributes leaves the user unknown.
	fl.handlers[arnMigrate] = func(map[string]any) error { return nil }
	_, err = f.passwordAuth(t, "ben", testPassword)
	wantCode(t, err, "UserNotFoundException")
}

func TestUserMigrationResetRequired(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = legacyUsers(map[string]string{"cat": testPassword}, StatusResetRequired)
	_, err := f.passwordAuth(t, "cat", testPassword)
	wantCode(t, err, "PasswordResetRequiredException")
	u := must[*AdminGetUserOutput](t)(f.svc.AdminGetUser(&AdminUserInput{UserPoolId: f.poolID, Username: "cat"}))
	if u.UserStatus != StatusResetRequired {
		t.Fatalf("status %s", u.UserStatus)
	}
}

func TestUserMigrationOnForgotPassword(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = legacyUsers(map[string]string{"dan": "unknown"}, "")

	out := must[*CodeDeliveryOutput](t)(f.svc.ForgotPassword(&ClientUserInput{ClientId: f.client.ClientId, Username: "dan"}))
	if out.CodeDeliveryDetails == nil || out.CodeDeliveryDetails.AttributeName != "email" {
		t.Fatalf("delivery %+v", out.CodeDeliveryDetails)
	}
	fl.mu.Lock()
	ev := fl.events[0]
	fl.mu.Unlock()
	if ev["triggerSource"] != migrateOnForgotPassword {
		t.Fatalf("event %v", ev)
	}
	if _, ok := ev["request"].(map[string]any)["password"]; ok {
		t.Fatal("forgot password migration event carries a password")
	}
	u := must[*AdminGetUserOutput](t)(f.svc.AdminGetUser(&AdminUserInput{UserPoolId: f.poolID, Username: "dan"}))
	if u.UserStatus != StatusResetRequired {
		t.Fatalf("status %s", u.UserStatus)
	}

	must[struct{}](t)(f.svc.ConfirmForgotPassword(&ConfirmForgotPasswordInput{
		ClientId: f.client.ClientId, Username: "dan", Password: testPassword,
		ConfirmationCode: f.code(t, "dan", purposeReset),
	}))
	must[*AuthOutput](t)(f.passwordAuth(t, "dan", testPassword))
}

func TestUserMigrationEmailUsernamePool(t *testing.T) {
	f, fl := migrationFixture(t, func(p *CreateUserPoolInput, _ *CreateUserPoolClientInput) {
		p.UsernameAttributes = []string{"email"}
	})
	fl.handlers[arnMigrate] = func(e map[string]any) error {
		e["response"] = map[string]any{"userAttributes": map[string]any{"email": e["userName"], "email_verified": "true"}}
		return nil
	}
	must[*AuthOutput](t)(f.passwordAuth(t, "eve@example.com", testPassword))
	must[*AuthOutput](t)(f.passwordAuth(t, "eve@example.com", testPassword))
	if n := len(fl.sources()); n != 3 { // one migration, two token generations
		t.Fatalf("sources %v", fl.sources())
	}
}

func TestUserMigrationHiddenByPreventUserExistenceErrors(t *testing.T) {
	f, fl := migrationFixture(t, func(_ *CreateUserPoolInput, c *CreateUserPoolClientInput) {
		c.PreventUserExistenceErrors = "ENABLED"
	})
	fl.handlers[arnMigrate] = func(map[string]any) error { return nil }
	_, err := f.passwordAuth(t, "fay", testPassword)
	wantCode(t, err, "NotAuthorizedException")
	if got := fl.sources(); len(got) != 1 || got[0] != migrateOnSignIn {
		t.Fatalf("sources %v", got)
	}
}

func TestUserMigrationOnUserAuthPassword(t *testing.T) {
	for _, prevent := range []string{"", "ENABLED"} {
		f, fl := migrationFixture(t, func(p *CreateUserPoolInput, c *CreateUserPoolClientInput) {
			p.Policies = &UserPoolPolicyType{SignInPolicy: &SignInPolicyType{AllowedFirstAuthFactors: []string{"PASSWORD", "EMAIL_OTP"}}}
			c.ExplicitAuthFlows = []string{"ALLOW_USER_AUTH", "ALLOW_REFRESH_TOKEN_AUTH"}
			c.PreventUserExistenceErrors = prevent
		})
		fl.handlers[arnMigrate] = legacyUsers(map[string]string{"gus": testPassword}, "")
		out, err := f.svc.InitiateAuth(&InitiateAuthInput{ClientId: f.client.ClientId, AuthFlow: "USER_AUTH", AuthParameters: map[string]string{
			"USERNAME": "gus", "PREFERRED_CHALLENGE": "PASSWORD", "PASSWORD": testPassword,
		}})
		if err != nil || out.AuthenticationResult == nil {
			t.Fatalf("prevent=%q: %+v %v", prevent, out, err)
		}
	}
}

func TestUserMigrationForgotPasswordNeedsRecoveryChannel(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = func(e map[string]any) error {
		e["response"] = map[string]any{"userAttributes": map[string]any{"email": "hal@example.com"}}
		return nil
	}
	_, err := f.svc.ForgotPassword(&ClientUserInput{ClientId: f.client.ClientId, Username: "hal"})
	wantCode(t, err, "InvalidParameterException")
	if _, err := f.svc.AdminGetUser(&AdminUserInput{UserPoolId: f.poolID, Username: "hal"}); err == nil {
		t.Fatal("unreachable user created")
	}
}

func TestUserMigrationSkippedWithoutPassword(t *testing.T) {
	f, fl := migrationFixture(t, nil)
	fl.handlers[arnMigrate] = legacyUsers(map[string]string{"ivy": ""}, "")
	_, err := f.passwordAuth(t, "ivy", "")
	wantCode(t, err, "UserNotFoundException")
	if len(fl.sources()) != 0 {
		t.Fatalf("trigger ran: %v", fl.sources())
	}
}
