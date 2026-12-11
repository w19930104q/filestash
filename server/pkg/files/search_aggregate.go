package files

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	. "github.com/mickael-kerjean/filestash/server/pkg/core"
	. "github.com/mickael-kerjean/filestash/server/pkg/utils"
)

const maxConcurrentStorageSearches = 8

type SearchStorageTarget struct {
	Name    string
	Params  map[string]string
	backend IBackend
}

func NewSearchStorageTarget(name string, params map[string]string, backend IBackend) SearchStorageTarget {
	return SearchStorageTarget{Name: name, Params: params, backend: backend}
}

type SearchStorageError struct {
	Storage string `json:"storage"`
	Message string `json:"message"`
}

type SearchStorageResult struct {
	Storage string  `json:"storage"`
	Type    string  `json:"type"`
	Results []IFile `json:"results"`
	Error   string  `json:"error,omitempty"`
}

type AggregatedSearchFile struct {
	File
	Storage   string   `json:"storage"`
	Locations []string `json:"locations"`
}

type AggregatedSearchResults struct {
	Files  []AggregatedSearchFile `json:"files"`
	Groups []SearchStorageResult  `json:"groups"`
	Errors []SearchStorageError   `json:"errors"`
}

// SearchAll runs the same query independently against every storage target.
// A failure in one target is returned as part of that target's group and does
// not prevent the other targets from returning their results.
func SearchAll(ctx App, targets []SearchStorageTarget, basePath, term string, engine ISearch) AggregatedSearchResults {
	results := AggregatedSearchResults{
		Files:  make([]AggregatedSearchFile, 0),
		Groups: make([]SearchStorageResult, len(targets)),
		Errors: make([]SearchStorageError, 0),
	}
	if engine == nil || len(targets) == 0 {
		results.Groups = make([]SearchStorageResult, 0)
		return results
	}

	requestCtx := ctx.Context
	if requestCtx == nil {
		requestCtx = context.Background()
	}
	requestCtx, stop := context.WithCancel(requestCtx)
	defer stop()

	workerLimit := maxConcurrentStorageSearches
	if len(targets) < workerLimit {
		workerLimit = len(targets)
	}
	semaphore := make(chan struct{}, workerLimit)
	var waitGroup sync.WaitGroup

	for index, target := range targets {
		if err := requestCtx.Err(); err != nil {
			results.Groups[index] = SearchStorageResult{
				Storage: storageName(target),
				Type:    target.Params["type"],
				Results: make([]IFile, 0),
				Error:   err.Error(),
			}
			results.Errors = append(results.Errors, SearchStorageError{
				Storage: storageName(target),
				Message: err.Error(),
			})
			continue
		}
		select {
		case semaphore <- struct{}{}:
		case <-requestCtx.Done():
			results.Groups[index] = SearchStorageResult{
				Storage: storageName(target),
				Type:    target.Params["type"],
				Results: make([]IFile, 0),
				Error:   requestCtx.Err().Error(),
			}
			results.Errors = append(results.Errors, SearchStorageError{
				Storage: storageName(target),
				Message: requestCtx.Err().Error(),
			})
			continue
		}
		waitGroup.Add(1)

		go func(index int, target SearchStorageTarget) {
			defer waitGroup.Done()
			defer func() { <-semaphore }()
			group := searchOneStorage(ctx, requestCtx, target, basePath, term, engine)
			results.Groups[index] = group
		}(index, target)
	}

	waitGroup.Wait()

	indexByPath := make(map[string]int)
	results.Errors = make([]SearchStorageError, 0)
	for _, group := range results.Groups {
		if group.Error != "" {
			results.Errors = append(results.Errors, SearchStorageError{
				Storage: group.Storage,
				Message: group.Error,
			})
		}
		for _, item := range group.Results {
			key := strings.ToLower(item.Path())
			if key == "" {
				key = strings.ToLower(item.Name())
			}
			if existing, ok := indexByPath[key]; ok {
				if !containsStorage(results.Files[existing].Storage, group.Storage) {
					results.Files[existing].Storage += ", " + group.Storage
				}
				results.Files[existing].Locations = append(
					results.Files[existing].Locations,
					group.Storage+":"+item.Path(),
				)
				continue
			}

			file, ok := item.(File)
			if !ok {
				file = File{
					FName: item.Name(),
					FType: fileType(item),
					FSize: item.Size(),
					FTime: modTime(item),
					FPath: item.Path(),
				}
			}
			indexByPath[key] = len(results.Files)
			results.Files = append(results.Files, AggregatedSearchFile{
				File:      file,
				Storage:   group.Storage,
				Locations: []string{group.Storage + ":" + item.Path()},
			})
		}
	}
	return results
}

func searchOneStorage(ctx App, requestCtx context.Context, target SearchStorageTarget, basePath, term string, engine ISearch) (group SearchStorageResult) {
	name := storageName(target)
	group = SearchStorageResult{
		Storage: name,
		Type:    target.Params["type"],
		Results: make([]IFile, 0),
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			group.Results = make([]IFile, 0)
			group.Error = fmt.Sprint(recovered)
		}
	}()

	backend := target.backend
	if backend == nil {
		ctx.Context = requestCtx
		var err error
		backend, err = NewBackend(&ctx, target.Params)
		if err != nil {
			group.Error = err.Error()
			return group
		}
	}
	if closer, ok := backend.(interface{ Close() error }); ok {
		defer closer.Close()
	}

	searchCtx := ctx
	searchCtx.Backend = backend
	searchCtx.Session = target.Params
	searchCtx.Context = requestCtx

	found, err := engine.Query(searchCtx, basePath, term)
	if err != nil {
		group.Error = err.Error()
		return group
	}
	group.Results = found
	return group
}

func storageName(target SearchStorageTarget) string {
	if name := strings.TrimSpace(target.Name); name != "" {
		return name
	}
	if name := strings.TrimSpace(target.Params["label"]); name != "" {
		return name
	}
	return target.Params["type"]
}

func containsStorage(storageList, storage string) bool {
	for _, item := range strings.Split(storageList, ",") {
		if strings.TrimSpace(item) == storage {
			return true
		}
	}
	return false
}

func fileType(item os.FileInfo) string {
	if item.IsDir() {
		return "directory"
	}
	return "file"
}

func modTime(item os.FileInfo) int64 {
	if item.ModTime().IsZero() {
		return 0
	}
	return item.ModTime().Unix()
}
