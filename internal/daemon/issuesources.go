package daemon

import (
	"github.com/lezli01/vincent/internal/api"
	"github.com/lezli01/vincent/internal/config"
	"github.com/lezli01/vincent/internal/github"
	"github.com/lezli01/vincent/internal/issuesource"
)

// The daemon's issue sources (task 142.4) outside the importer: the
// per-provider registry a re-pull reads through (task 172 decision 10,
// POST /v1/issues/{id}/refresh). The importer is handed its sources
// directly (issuesyncer.go). Nothing here writes to a provider: since task
// 172 nothing does.

// The reasons a provider's source is not available, as the re-pull's
// source_unavailable reports them in details.why.
const (
	sourceReasonDisabled = "disabled"
	sourceReasonNoClient = "no_client"
)

// issueSources is the registry: each provider's source, available exactly
// when that provider's importer gates are open — its enabled switch and
// poll_interval — and a source is wired. A provider it does not know is
// no_client. jira may be nil (no Jira client wired).
func issueSources(cfg func() config.Config, client *github.Client, jira issuesource.Source) api.IssueSourceFunc {
	var gh issuesource.Source
	if client != nil {
		// A re-pull addresses its row by the remote (or, for Jira, through
		// the project) and binds no origin, so the source takes no git
		// runner.
		gh = issuesource.NewGitHub(client, nil)
	}
	return func(provider string) (issuesource.Source, string) {
		c := cfg()
		switch provider {
		case issuesource.ProviderGitHub:
			return gated(c.GitHub.Polls(), gh)
		case issuesource.ProviderJira:
			return gated(c.Jira.Polls(), jira)
		}
		return nil, sourceReasonNoClient
	}
}

// gated is one provider's entry: disabled when its switches are off,
// no_client when they are on and no source is wired.
func gated(polls bool, src issuesource.Source) (issuesource.Source, string) {
	switch {
	case !polls:
		return nil, sourceReasonDisabled
	case src == nil:
		return nil, sourceReasonNoClient
	}
	return src, ""
}
