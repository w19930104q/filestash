package files

import (
	"net/http"
	stdpath "path"
	"strings"

	. "github.com/mickael-kerjean/filestash/server/pkg/config"
	. "github.com/mickael-kerjean/filestash/server/pkg/core"
	. "github.com/mickael-kerjean/filestash/server/pkg/kernel"
	. "github.com/mickael-kerjean/filestash/server/pkg/permissions"
	. "github.com/mickael-kerjean/filestash/server/pkg/utils"
)

func FileSearchAll(ctx *App, res http.ResponseWriter, req *http.Request) {
	path := req.URL.Query().Get("path")
	if path == "" {
		path = "/"
	}
	isDirectory := strings.HasSuffix(path, "/")
	path = stdpath.Clean(path)
	if isDirectory {
		path = EnforceDirectory(path)
	}
	if !strings.HasPrefix(path, "/") {
		SendErrorResult(res, ErrFilesystemError)
		return
	}
	if CanRead(ctx) == false {
		Log.Debug("ctrl::search_all 'can not read \"%s\"'", path)
		SendErrorResult(res, ErrPermissionDenied)
		return
	}

	engine := Hooks.Get.SearchEngine()
	if engine == nil {
		SendErrorResult(res, ErrMissingDependency)
		return
	}

	targets := searchTargetsFromConnections(Config.Connections(), ctx.Session)

	SendSuccessResults(res, SearchAll(*ctx, targets, path, req.URL.Query().Get("q"), engine))
}

func searchTargetsFromConnections(connections []map[string]any, session map[string]string) []SearchStorageTarget {
	targets := make([]SearchStorageTarget, 0, len(connections))
	for _, connection := range connections {
		params := make(map[string]string, len(connection)+len(session))
		for key, value := range connection {
			params[key] = NewStringFromInterface(value)
		}
		allowedSessionFields := map[string]struct{}{
			"label": {},
			"path":  {},
			"type":  {},
		}
		for _, field := range Backend.Get(params["type"]).LoginForm().Elmnts {
			allowedSessionFields[field.Name] = struct{}{}
		}
		for key, value := range session {
			_, allowed := allowedSessionFields[key]
			if _, exists := params[key]; allowed && !exists {
				params[key] = value
			}
		}
		if params["type"] == "" {
			continue
		}
		if params["label"] == "" {
			params["label"] = params["type"]
		}
		targets = append(targets, SearchStorageTarget{
			Name:   params["label"],
			Params: params,
		})
	}
	return targets
}
