// Package cognito serves the Cognito User Pools JSON 1.1 API, the per-pool
// JWKS and OpenID discovery documents, and Tarn's admin routes for pending codes.
package cognito

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	cognitosvc "github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/cors"
	"github.com/google/uuid"
)

const targetPrefix = "AWSCognitoIdentityProviderService."

// IsCognitoRequest reports whether r targets the Cognito User Pools API.
func IsCognitoRequest(r *http.Request) bool {
	_, ok := awsproto.TargetAction(r, targetPrefix)
	return ok
}

var corsPolicy = cors.Policy{
	AllowOrigins:  []string{"*"},
	AllowMethods:  []string{http.MethodPost},
	AllowHeaders:  []string{"*"},
	ExposeHeaders: []string{"x-amzn-requestid", "x-amzn-errortype", "x-amzn-errormessage", "date"},
	MaxAge:        600,
}

func applyCORS(w http.ResponseWriter, r *http.Request) {
	if req, ok := cors.FromHTTP(r.Method, r.Header); ok {
		maps.Copy(w.Header(), corsPolicy.ResponseHeaders(req))
	}
}

// IsPreflight reports whether r is a CORS preflight for an AWS JSON-protocol call.
func IsPreflight(r *http.Request) bool {
	req, ok := cors.FromHTTP(r.Method, r.Header)
	return ok && req.Preflight && slices.Contains(req.Headers, "x-amz-target")
}

// Preflight answers a JSON-protocol CORS preflight.
func Preflight(w http.ResponseWriter, r *http.Request) {
	applyCORS(w, r)
	w.WriteHeader(http.StatusOK)
}

// Handler serves one account's Cognito API.
type Handler struct{ svc *cognitosvc.Service }

// NewHandler creates a Cognito API handler.
func NewHandler(svc *cognitosvc.Service) *Handler { return &Handler{svc: svc} }

// Service returns the underlying Cognito service.
func (h *Handler) Service() *cognitosvc.Service { return h.svc }

type service = cognitosvc.Service

func serErr(err error) error {
	return &cognitosvc.Error{Code: "SerializationException", Message: err.Error()}
}

func op[I, O any](fn func(*service, *I) (O, error)) func(*service, []byte) (any, error) {
	return awsproto.Op(fn, serErr)
}

var operations = map[string]func(*service, []byte) (any, error){
	"CreateUserPool":                   op((*service).CreateUserPool),
	"DescribeUserPool":                 op((*service).DescribeUserPool),
	"UpdateUserPool":                   op((*service).UpdateUserPool),
	"DeleteUserPool":                   op((*service).DeleteUserPool),
	"ListUserPools":                    op((*service).ListUserPools),
	"AddCustomAttributes":              op((*service).AddCustomAttributes),
	"GetUserPoolMfaConfig":             op((*service).GetUserPoolMfaConfig),
	"SetUserPoolMfaConfig":             op((*service).SetUserPoolMfaConfig),
	"ListTagsForResource":              op((*service).ListTagsForResource),
	"TagResource":                      op((*service).TagResource),
	"UntagResource":                    op((*service).UntagResource),
	"CreateUserPoolClient":             op((*service).CreateUserPoolClient),
	"DescribeUserPoolClient":           op((*service).DescribeUserPoolClient),
	"UpdateUserPoolClient":             op((*service).UpdateUserPoolClient),
	"DeleteUserPoolClient":             op((*service).DeleteUserPoolClient),
	"ListUserPoolClients":              op((*service).ListUserPoolClients),
	"CreateUserPoolDomain":             op((*service).CreateUserPoolDomain),
	"DescribeUserPoolDomain":           op((*service).DescribeUserPoolDomain),
	"UpdateUserPoolDomain":             op((*service).UpdateUserPoolDomain),
	"DeleteUserPoolDomain":             op((*service).DeleteUserPoolDomain),
	"CreateResourceServer":             op((*service).CreateResourceServer),
	"DescribeResourceServer":           op((*service).DescribeResourceServer),
	"UpdateResourceServer":             op((*service).UpdateResourceServer),
	"DeleteResourceServer":             op((*service).DeleteResourceServer),
	"ListResourceServers":              op((*service).ListResourceServers),
	"CreateGroup":                      op((*service).CreateGroup),
	"GetGroup":                         op((*service).GetGroup),
	"UpdateGroup":                      op((*service).UpdateGroup),
	"DeleteGroup":                      op((*service).DeleteGroup),
	"ListGroups":                       op((*service).ListGroups),
	"ListUsersInGroup":                 op((*service).ListUsersInGroup),
	"AdminAddUserToGroup":              op((*service).AdminAddUserToGroup),
	"AdminRemoveUserFromGroup":         op((*service).AdminRemoveUserFromGroup),
	"AdminListGroupsForUser":           op((*service).AdminListGroupsForUser),
	"AdminCreateUser":                  op((*service).AdminCreateUser),
	"AdminGetUser":                     op((*service).AdminGetUser),
	"AdminUpdateUserAttributes":        op((*service).AdminUpdateUserAttributes),
	"AdminDeleteUserAttributes":        op((*service).AdminDeleteUserAttributes),
	"AdminSetUserPassword":             op((*service).AdminSetUserPassword),
	"AdminEnableUser":                  op((*service).AdminEnableUser),
	"AdminDisableUser":                 op((*service).AdminDisableUser),
	"AdminDeleteUser":                  op((*service).AdminDeleteUser),
	"AdminConfirmSignUp":               op((*service).AdminConfirmSignUp),
	"AdminResetUserPassword":           op((*service).AdminResetUserPassword),
	"AdminUserGlobalSignOut":           op((*service).AdminUserGlobalSignOut),
	"AdminListUserAuthEvents":          op((*service).AdminListUserAuthEvents),
	"AdminInitiateAuth":                op((*service).AdminInitiateAuth),
	"AdminRespondToAuthChallenge":      op((*service).AdminRespondToAuthChallenge),
	"ListUsers":                        op((*service).ListUsers),
	"SignUp":                           op((*service).SignUp),
	"ConfirmSignUp":                    op((*service).ConfirmSignUp),
	"ResendConfirmationCode":           op((*service).ResendConfirmationCode),
	"InitiateAuth":                     op((*service).InitiateAuth),
	"RespondToAuthChallenge":           op((*service).RespondToAuthChallenge),
	"ForgotPassword":                   op((*service).ForgotPassword),
	"ConfirmForgotPassword":            op((*service).ConfirmForgotPassword),
	"GetUser":                          op((*service).GetUser),
	"UpdateUserAttributes":             op((*service).UpdateUserAttributes),
	"DeleteUser":                       op((*service).DeleteUser),
	"ChangePassword":                   op((*service).ChangePassword),
	"GlobalSignOut":                    op((*service).GlobalSignOut),
	"RevokeToken":                      op((*service).RevokeToken),
	"GetUserAttributeVerificationCode": op((*service).GetUserAttributeVerificationCode),
	"VerifyUserAttribute":              op((*service).VerifyUserAttribute),
	"SetUserMFAPreference":             op((*service).SetUserMFAPreference),
	"AdminSetUserMFAPreference":        op((*service).AdminSetUserMFAPreference),
}

// Dispatch routes a JSON 1.1 request by its X-Amz-Target action.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	applyCORS(w, r)
	w.Header().Set("X-Amzn-Requestid", uuid.NewString())
	action, _ := awsproto.TargetAction(r, targetPrefix)
	fn, ok := operations[action]
	if !ok {
		log.Printf("[cognito] unhandled action %s", action)
		writeError(w, cognitosvc.NotImplemented(action))
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, serErr(err))
		return
	}
	out, err := fn(h.svc, body)
	if err != nil {
		writeError(w, err)
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, out)
}

// ServeWellKnown answers the pool's JWKS and OpenID discovery routes.
func (h *Handler) ServeWellKnown(w http.ResponseWriter, poolID, path string) bool {
	var (
		out any
		err error
	)
	switch path {
	case ".well-known/jwks.json":
		out, err = h.svc.JWKS(poolID)
	case ".well-known/openid-configuration":
		out, err = h.svc.OpenIDConfiguration(poolID)
	default:
		return false
	}
	if err != nil {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	awsproto.WriteJSON(w, http.StatusOK, out)
	return true
}

// Identifiers are the request fields that name the pool a call is for.
type Identifiers struct {
	UserPoolId  string `json:"UserPoolId"`
	ClientId    string `json:"ClientId"`
	AccessToken string `json:"AccessToken"`
}

// ReadIdentifiers extracts the pool, client and access token from a request body.
func ReadIdentifiers(body []byte) Identifiers {
	var ids Identifiers
	_ = json.Unmarshal(body, &ids)
	return ids
}

// ResolveAccount finds the account a Cognito request belongs to.
func ResolveAccount(index *cognitosvc.Index, body []byte, signed bool) (string, bool) {
	ids := ReadIdentifiers(body)
	if ids.ClientId != "" {
		if acct, ok := index.AccountForClient(ids.ClientId); ok {
			return acct, true
		}
	}
	if ids.AccessToken != "" {
		if acct, ok := index.AccountForPool(cognitosvc.PoolIDFromToken(ids.AccessToken)); ok {
			return acct, true
		}
	}
	if ids.UserPoolId != "" && !signed {
		return index.AccountForPool(ids.UserPoolId)
	}
	return "", false
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var ce *cognitosvc.Error
	if !errors.As(err, &ce) {
		log.Printf("[cognito] internal error: %v", err)
		ce, status = &cognitosvc.Error{Code: "InternalErrorException", Message: err.Error()}, http.StatusInternalServerError
	}
	awsproto.WriteAMZError(w, awsproto.ContentAMZ11, status, ce.Code, ce.Message)
}

// --- Dashboard routes (/_tarn/admin/cognito/...) ---

// PendingCodes serves GET /_tarn/admin/cognito/pools/{poolId}/codes and .../users/{username}/codes.
func (h *Handler) PendingCodes(w http.ResponseWriter, r *http.Request) {
	codes, err := h.svc.PendingCodes(r.PathValue("poolId"), r.PathValue("username"))
	writeAdmin(w, map[string]any{"codes": codes}, err)
}

// PoolDetail serves GET /_tarn/admin/cognito/pools/{poolId}.
func (h *Handler) PoolDetail(w http.ResponseWriter, r *http.Request) {
	d, err := h.svc.PoolDetail(r.PathValue("poolId"))
	writeAdmin(w, d, err)
}

// ClientSecret serves GET /_tarn/admin/cognito/pools/{poolId}/clients/{clientId}/secret.
func (h *Handler) ClientSecret(w http.ResponseWriter, r *http.Request) {
	secret, err := h.svc.ClientSecret(r.PathValue("poolId"), r.PathValue("clientId"))
	writeAdmin(w, map[string]string{"clientSecret": secret}, err)
}

// UserAction serves POST /_tarn/admin/cognito/pools/{poolId}/users/{username}/{action}.
func (h *Handler) UserAction(w http.ResponseWriter, r *http.Request) {
	poolID, username := r.PathValue("poolId"), r.PathValue("username")
	user := &cognitosvc.AdminUserInput{UserPoolId: poolID, Username: username}
	var err error
	switch action := r.PathValue("action"); action {
	case "confirm":
		_, err = h.svc.AdminConfirmSignUp(&cognitosvc.AdminConfirmSignUpInput{UserPoolId: poolID, Username: username})
	case "enable":
		_, err = h.svc.AdminEnableUser(user)
	case "disable":
		_, err = h.svc.AdminDisableUser(user)
	case "sign-out":
		_, err = h.svc.AdminUserGlobalSignOut(user)
	case "delete":
		_, err = h.svc.AdminDeleteUser(user)
	case "reset-password":
		_, err = h.svc.AdminResetUserPassword(&cognitosvc.AdminResetUserPasswordInput{UserPoolId: poolID, Username: username})
	case "set-password":
		var body struct {
			Password  string `json:"password"`
			Permanent bool   `json:"permanent"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			awsproto.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Body must be JSON with a password."})
			return
		}
		_, err = h.svc.AdminSetUserPassword(&cognitosvc.AdminSetUserPasswordInput{
			UserPoolId: poolID, Username: username, Password: body.Password, Permanent: body.Permanent,
		})
	default:
		awsproto.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "Unknown action " + action})
		return
	}
	writeAdmin(w, map[string]bool{"ok": true}, err)
}

// MintTokens serves POST /_tarn/admin/cognito/pools/{poolId}/tokens.
func (h *Handler) MintTokens(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ClientID string `json:"clientId"`
		Username string `json:"username"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		awsproto.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Body must be JSON with clientId and username."})
		return
	}
	res, err := h.svc.MintTokens(r.PathValue("poolId"), body.ClientID, body.Username)
	writeAdmin(w, res, err)
}

// DecodeToken serves POST /_tarn/admin/cognito/decode.
func (h *Handler) DecodeToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		awsproto.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "Body must be JSON with a token."})
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, h.svc.DecodeToken(body.Token))
}

func writeAdmin(w http.ResponseWriter, v any, err error) {
	if err == nil {
		awsproto.WriteJSON(w, http.StatusOK, v)
		return
	}
	var ce *cognitosvc.Error
	if !errors.As(err, &ce) {
		awsproto.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	status := http.StatusBadRequest
	if ce.Code == "ResourceNotFoundException" || ce.Code == "UserNotFoundException" {
		status = http.StatusNotFound
	}
	awsproto.WriteJSON(w, status, map[string]string{"error": ce.Message, "code": ce.Code})
}
