package files

import (
	"net/http"
	"os"
	"strings"

	"github.com/mickael-kerjean/filestash/server/pkg/config"
	"github.com/mickael-kerjean/filestash/server/pkg/core"
	"github.com/mickael-kerjean/filestash/server/pkg/quota"
	"github.com/mickael-kerjean/filestash/server/pkg/utils"
)

var quotaConfigKeys = []string{
	"quota",
	"quota_limit",
	"quota_limit_bytes",
	"storage_quota",
	"capacity",
	"max_storage",
	"max_storage_bytes",
	"upload_quota",
}

var quotaUserKeys = []string{
	"quota_user",
	"username",
	"user",
	"email",
	"preferred_username",
	"sub",
	"userID",
	"access_key_id",
}

type quotaConfig struct {
	Scope quota.Scope
	Limit int64
}

// quotaConfigForSession resolves the per-user, per-backend cap. Administrative
// connection configuration has precedence over values carried by a session.
func quotaConfigForSession(session map[string]string) quotaConfig {
	backendID := quotaBackendID(session, nil)
	userID := quotaUserID(session)

	if cfg, ok := quotaConnectionConfig(session); ok {
		return cfg
	}
	if limit := quotaGlobalConfig(); limit > 0 {
		return quotaConfig{
			Scope: quota.Scope{Backend: session["type"], User: userID},
			Limit: limit,
		}
	}
	if limit := quotaEnvironmentConfig(session["type"]); limit > 0 {
		return quotaConfig{Scope: quota.Scope{Backend: session["type"], User: userID}, Limit: limit}
	}

	// Sessions produced by an authenticated attribute mapping can carry a
	// server-configured quota. Plain direct-login fields are also accepted as
	// a compatibility fallback when no administrator policy is present.
	for _, key := range quotaConfigKeys {
		raw := strings.TrimSpace(session[key])
		if raw == "" {
			continue
		}
		limit, err := quota.ParseSize(raw)
		if err != nil {
			utils.Log.Warning("files::quota invalid session quota key=%s value=%q err=%s", key, raw, err.Error())
			continue
		}
		if limit > 0 {
			return quotaConfig{Scope: quota.Scope{Backend: backendID, User: userID}, Limit: limit}
		}
	}
	return quotaConfig{Scope: quota.Scope{Backend: backendID, User: userID}}
}

func quotaConnectionConfig(session map[string]string) (quotaConfig, bool) {
	var labeled []map[string]any
	var matched []map[string]any

	for _, conn := range config.Config.Connections() {
		if utils.NewStringFromInterface(conn["type"]) != session["type"] {
			continue
		}
		if !quotaConnectionMatches(session, conn) {
			continue
		}
		matched = append(matched, conn)
		if label := strings.TrimSpace(session["backend_label"]); label != "" &&
			utils.NewStringFromInterface(conn["label"]) == label {
			labeled = append(labeled, conn)
		}
	}

	for _, candidates := range [][]map[string]any{labeled, matched} {
		var best int64
		var selected map[string]any
		for _, conn := range candidates {
			limit, ok := quotaLimitFromConnection(conn)
			if !ok || limit <= 0 {
				continue
			}
			if best == 0 || limit < best {
				best = limit
				selected = conn
			}
		}
		if selected != nil {
			return quotaConfig{
				Scope: quota.Scope{Backend: quotaBackendID(session, selected), User: quotaUserID(session)},
				Limit: best,
			}, true
		}
	}
	return quotaConfig{}, false
}

func quotaConnectionMatches(session map[string]string, conn map[string]any) bool {
	if label := strings.TrimSpace(session["backend_label"]); label != "" {
		return utils.NewStringFromInterface(conn["label"]) == label
	}
	for key, pin := range conn {
		switch key {
		case "type", "label":
			continue
		}
		if isQuotaConfigKey(key) {
			continue
		}
		if pin == nil {
			continue
		}
		if key == "path" {
			configPath, ok := pin.(string)
			if !ok {
				configPath = utils.NewStringFromInterface(pin)
			}
			if configPath == "" {
				configPath = "/"
			}
			if !strings.HasPrefix(session["path"], configPath) {
				return false
			}
			continue
		}
		if utils.NewStringFromInterface(pin) != session[key] {
			return false
		}
	}
	return true
}

func isQuotaConfigKey(key string) bool {
	for _, candidate := range quotaConfigKeys {
		if key == candidate {
			return true
		}
	}
	return false
}

func quotaLimitFromConnection(conn map[string]any) (int64, bool) {
	for _, key := range quotaConfigKeys {
		value, ok := conn[key]
		if !ok || value == nil {
			continue
		}
		limit, err := quota.ParseSize(value)
		if err != nil {
			utils.Log.Warning("files::quota invalid connection quota key=%s err=%s", key, err.Error())
			continue
		}
		return limit, true
	}
	if raw, ok := conn["quota"].(map[string]any); ok {
		if limit, found := quotaLimitFromConnection(raw); found {
			return limit, true
		}
	}
	return 0, false
}

func quotaGlobalConfig() int64 {
	raw := config.Config.Get("general.storage_quota").Interface()
	limit, err := quota.ParseSize(raw)
	if err != nil {
		utils.Log.Warning("files::quota invalid general.storage_quota=%v err=%s", raw, err.Error())
		return 0
	}
	return limit
}

func quotaEnvironmentConfig(backendType string) int64 {
	for _, key := range []string{
		"FILESTASH_QUOTA_" + strings.ToUpper(strings.ReplaceAll(backendType, "-", "_")),
		"FILESTASH_QUOTA",
	} {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			continue
		}
		limit, err := quota.ParseSizeString(raw)
		if err != nil {
			utils.Log.Warning("files::quota invalid environment quota key=%s err=%s", key, err.Error())
			continue
		}
		return limit
	}
	return 0
}

func quotaBackendID(session map[string]string, conn map[string]any) string {
	if conn != nil {
		if label := strings.TrimSpace(utils.NewStringFromInterface(conn["label"])); label != "" {
			return "connection:" + label
		}
	}
	if label := strings.TrimSpace(session["backend_label"]); label != "" {
		return "connection:" + label
	}
	if backend := strings.TrimSpace(session["backend"]); backend != "" {
		return backend
	}
	if backend := strings.TrimSpace(session["type"]); backend != "" {
		return "backend:" + backend
	}
	return "backend:unknown"
}

func quotaUserID(session map[string]string) string {
	for _, key := range quotaUserKeys {
		if value := strings.TrimSpace(session[key]); value != "" {
			return key + ":" + value
		}
	}
	return "session:" + utils.GenerateID(session)
}

func quotaAccount(b core.IBackend) *quota.Account {
	if qb, ok := b.(*quota.Backend); ok {
		return qb.Account()
	}
	if unwrapper, ok := b.(interface{ Unwrap() core.IBackend }); ok {
		return quotaAccount(unwrapper.Unwrap())
	}
	return nil
}

func checkRequestQuota(ctx *core.App, req *http.Request, path string) error {
	account := quotaAccount(ctx.Backend)
	if account == nil {
		return nil
	}
	if req.ContentLength < 0 {
		return account.CheckWritable()
	}
	return account.CheckPath(path, req.ContentLength)
}

func sendQuotaAwareError(res http.ResponseWriter, err error) bool {
	return quota.WriteError(res, err)
}

// SanitizeUntrustedQuotaSession removes quota routing/override fields that a
// direct login client must not be able to set. The SSO/attribute-mapping path
// builds its session map server-side and may populate these fields itself.
func SanitizeUntrustedQuotaSession(session map[string]string) {
	delete(session, "backend_label")
	delete(session, "quota_user")
	for _, key := range quotaConfigKeys {
		delete(session, key)
	}
}
