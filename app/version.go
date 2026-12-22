// Modified by Durable Alpha, 2026: changes from the upstream commit named in NOTICE.

package app

import (
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
)

const devVersion = "dev"

// shortCommitLen is how much of a commit hash the board shows: enough to find
// it with git, short enough to sit beside the version in the footer.
const shortCommitLen = 8

// ownModulePath is this module's import path. It is read off a type the module
// declares, so a fork that renames the module has nothing here to update.
var ownModulePath = strings.TrimSuffix(reflect.TypeFor[BuildInfo]().PkgPath(), "/app")

// resolveVersion falls back to the module version so `go install` builds, which
// carry no ldflags, report the tag they came from. Pseudo-versions stay "dev":
// they name a commit rather than a release.
func resolveVersion(embedded string, info *debug.BuildInfo, ok bool) string {
	if embedded == "" {
		embedded = devVersion
	}
	if embedded != devVersion {
		return embedded
	}
	if !ok || info == nil {
		return devVersion
	}
	moduleVersion := strings.TrimPrefix(info.Main.Version, "v")
	if strings.ContainsAny(moduleVersion, "-+") || strings.Count(moduleVersion, ".") != 2 {
		return devVersion
	}
	for _, field := range strings.Split(moduleVersion, ".") {
		if _, err := strconv.Atoi(field); err != nil {
			return devVersion
		}
	}
	return moduleVersion
}

// resolveCommit names the commit of this module's code that the binary runs,
// shortened for the board, or "" when the build recorded none.
//
// A commit stamped into tracing.Revision with -ldflags wins: the release
// build sets one. Without
// it the answer depends on which main linked this module. When it is this
// module's own main, `go build` in a checkout records vcs.revision, and
// vcs.modified marks a tree with uncommitted changes as "-dirty"; `go install
// module@commit` records the commit in a pseudo-version instead. When another
// module's main links this one as a dependency (a company build composing its
// own extensions), the main module's VCS stamp names that other repository's
// commit, and is often absent anyway, so it is not used: the version the
// dependency is pinned at names this module's commit whenever it is a
// pseudo-version, on `go run` as much as on `go build`. A tagged release or a
// replace pointing at a local directory names no commit, and neither does `go
// run` of this module's own main.
func resolveCommit(embedded string, info *debug.BuildInfo, ok bool) string {
	if embedded = strings.TrimSpace(embedded); embedded != "" {
		return shortCommit(embedded)
	}
	if !ok || info == nil {
		return ""
	}
	if info.Main.Path == ownModulePath {
		var revision string
		var modified bool
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
		if revision == "" {
			return shortCommit(pseudoVersionRevision(info.Main.Version))
		}
		if modified {
			return shortCommit(revision) + "-dirty"
		}
		return shortCommit(revision)
	}
	for _, dep := range info.Deps {
		if dep == nil || dep.Path != ownModulePath {
			continue
		}
		if dep.Replace != nil {
			return shortCommit(pseudoVersionRevision(dep.Replace.Version))
		}
		return shortCommit(pseudoVersionRevision(dep.Version))
	}
	return ""
}

func shortCommit(hash string) string {
	if len(hash) > shortCommitLen {
		return hash[:shortCommitLen]
	}
	return hash
}

// pseudoVersionRevision is the commit a pseudo-version such as
// v1.7.1-0.20261205041950-1fc6291b0a6a names, or "" for any other version.
// golang.org/x/mod/module has this as PseudoVersionRev, but nothing else in
// the binary links that module, and one split is not worth shipping it and
// its licence.
func pseudoVersionRevision(version string) string {
	if build := strings.IndexByte(version, '+'); build >= 0 {
		version = version[:build]
	}
	dash := strings.LastIndexByte(version, '-')
	if dash < 0 {
		return ""
	}
	head, revision := version[:dash], version[dash+1:]
	timestamp := head[strings.LastIndexAny(head, "-.")+1:]
	if !strings.HasPrefix(head, "v") || len(timestamp) != 14 || !onlyOf(timestamp, "0123456789") ||
		len(revision) != 12 || !onlyOf(revision, "0123456789abcdef") {
		return ""
	}
	return revision
}

func onlyOf(text, alphabet string) bool {
	return strings.Trim(text, alphabet) == ""
}
