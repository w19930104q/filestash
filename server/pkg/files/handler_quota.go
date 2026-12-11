package files

import (
	"net/http"

	. "github.com/mickael-kerjean/filestash/server/pkg/core"
	. "github.com/mickael-kerjean/filestash/server/pkg/kernel"
	"github.com/mickael-kerjean/filestash/server/pkg/quota"
)

// FileQuota returns the caller's independent usage and configured limit for
// the current backend. When quota enforcement is not configured it reports
// enabled=false and a remaining value of -1 (unlimited).
func FileQuota(ctx *App, res http.ResponseWriter, _ *http.Request) {
	account := quotaAccount(ctx.Backend)
	if account == nil {
		SendSuccessResult(res, quota.Status{Enabled: false, Remaining: -1})
		return
	}
	SendSuccessResult(res, account.Status())
}
