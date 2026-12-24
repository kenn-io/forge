package github

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
	"golang.org/x/mod/semver"
)

const repoOverviewTimelineLimit = 30

func repoProviderHostFromDB(repo db.Repo) string {
	if repo.PlatformHost != "" {
		return repo.PlatformHost
	}
	kind := platform.Kind(repo.Platform)
	if kind == "" {
		kind = platform.KindGitHub
	}
	if host, ok := platform.DefaultHost(kind); ok {
		return host
	}
	return platform.DefaultGitHubHost
}

func (s *Syncer) syncRepoOverview(
	ctx context.Context,
	client Client,
	repo RepoRef,
	repoID int64,
	cloneFetchOK bool,
) {
	selectedReleases, err := listDisplayReleases(ctx, client, repo, 3)
	if err != nil {
		logSyncFailure(ctx, slog.LevelWarn, "list repo releases failed", err,
			"repo", repo.Owner+"/"+repo.Name,
		)
		return
	}

	overview := db.RepoOverview{}
	for _, release := range selectedReleases {
		overview.Releases = append(overview.Releases, repoReleaseFromGitHub(release))
	}
	if len(overview.Releases) > 0 {
		overview.LatestRelease = &overview.Releases[0]
		// A backport can be published more recently than GitHub's designated release.
		latest, err := client.GetLatestRelease(ctx, repo.Owner, repo.Name)
		if err != nil && platformgithub.StatusCode(err) != http.StatusNotFound {
			logSyncFailure(ctx, slog.LevelWarn, "get latest repo release failed", err, "repo", repo.Owner+"/"+repo.Name)
			return
		}
		if latest.GetTagName() != "" {
			release := repoReleaseFromGitHub(latest)
			overview.LatestRelease = &release
		}
	}

	var timelineTags []string
	var selectedTags []*gh.RepositoryTag
	if len(selectedReleases) == 0 {
		tags, err := client.ListTags(ctx, repo.Owner, repo.Name, 3)
		if err != nil {
			logSyncFailure(ctx, slog.LevelWarn, "list repo tags failed", err,
				"repo", repo.Owner+"/"+repo.Name,
			)
			return
		}
		selectedTags = displayTags(tags, 3)
		for _, tag := range selectedTags {
			overview.Releases = append(overview.Releases, repoReleaseFromTag(
				repo.PlatformHost,
				repo.Owner,
				repo.Name,
				tag,
			))
		}
		if len(overview.Releases) > 0 {
			overview.LatestRelease = &overview.Releases[0]
		}
		for _, tag := range selectedTags {
			timelineTags = append(timelineTags, tag.GetName())
		}
	} else {
		for _, release := range selectedReleases {
			timelineTags = append(timelineTags, release.GetTagName())
		}
	}

	s.addRepoOverviewTimeline(ctx, repo, cloneFetchOK, timelineTags, &overview)

	if err := s.db.UpsertRepoOverview(ctx, repoID, overview); err != nil {
		slog.Warn("store repo overview failed",
			"repo", repo.Owner+"/"+repo.Name, "err", err,
		)
	}
}

func (s *Syncer) syncProviderRepoOverview(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	cloneFetchOK bool,
) {
	var selectedReleases []platform.Release
	var latest platform.Release
	releaseReader, err := s.releaseReaderFor(repo)
	switch {
	case err == nil:
		releases, err := releaseReader.ListReleases(ctx, platformRepoRef(repo))
		if err != nil {
			logSyncFailure(ctx, slog.LevelWarn, "list repo releases failed", err,
				"repo", repo.Owner+"/"+repo.Name,
			)
			return
		}
		selectedReleases, latest = displayPlatformReleases(releases, 3)
	case !errors.Is(err, platform.ErrUnsupportedCapability):
		slog.Warn("resolve repo release reader failed",
			"repo", repo.Owner+"/"+repo.Name, "err", err,
		)
		return
	}

	overview := db.RepoOverview{}
	for _, release := range selectedReleases {
		overview.Releases = append(overview.Releases, repoReleaseFromPlatform(release))
	}
	if len(overview.Releases) > 0 {
		release := repoReleaseFromPlatform(latest)
		overview.LatestRelease = &release
	}

	timelineTags := make([]string, 0, len(selectedReleases))
	if len(selectedReleases) == 0 {
		tagReader, err := s.tagReaderFor(repo)
		switch {
		case err == nil:
			tags, err := tagReader.ListTags(ctx, platformRepoRef(repo))
			if err != nil {
				logSyncFailure(ctx, slog.LevelWarn, "list repo tags failed", err,
					"repo", repo.Owner+"/"+repo.Name,
				)
				return
			}
			for _, tag := range displayPlatformTags(tags, 3) {
				overview.Releases = append(overview.Releases, repoReleaseFromPlatformTag(tag))
				timelineTags = append(timelineTags, tag.Name)
			}
			if len(overview.Releases) > 0 {
				overview.LatestRelease = &overview.Releases[0]
			}
		case !errors.Is(err, platform.ErrUnsupportedCapability):
			slog.Warn("resolve repo tag reader failed",
				"repo", repo.Owner+"/"+repo.Name, "err", err,
			)
			return
		}
	} else {
		for _, release := range selectedReleases {
			timelineTags = append(timelineTags, release.TagName)
		}
	}

	s.addRepoOverviewTimeline(ctx, repo, cloneFetchOK, timelineTags, &overview)

	if err := s.db.UpsertRepoOverview(ctx, repoID, overview); err != nil {
		slog.Warn("store repo overview failed",
			"repo", repo.Owner+"/"+repo.Name, "err", err,
		)
	}
}

func (s *Syncer) addRepoOverviewTimeline(
	ctx context.Context,
	repo RepoRef,
	cloneFetchOK bool,
	tags []string,
	overview *db.RepoOverview,
) {
	if len(tags) == 0 || s.clones == nil || !cloneFetchOK {
		return
	}
	host := repo.PlatformHost
	if host == "" {
		host = "github.com"
	}
	latestTag := overview.LatestRelease.TagName
	count, _, countErr := s.clones.CommitTimelineSinceTag(
		ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name, latestTag, 1,
	)
	if countErr != nil {
		slog.Warn("count commits since latest version failed",
			"repo", repo.Owner+"/"+repo.Name,
			"tag", latestTag, "err", countErr,
		)
	} else {
		overview.CommitsSinceRelease = &count
	}

	timelineTag := tags[len(tags)-1]
	_, points, err := s.clones.CommitTimelineSinceTag(
		ctx, string(repoPlatform(repo)), host, repo.Owner, repo.Name,
		timelineTag, repoOverviewTimelineLimit,
	)
	if err != nil {
		slog.Warn("build repo commit timeline failed",
			"repo", repo.Owner+"/"+repo.Name,
			"tag", timelineTag, "err", err,
		)
		return
	}
	overview.CommitTimeline = make([]db.RepoCommitTimelinePoint, 0, len(points))
	for _, point := range points {
		overview.CommitTimeline = append(overview.CommitTimeline, db.RepoCommitTimelinePoint{
			SHA:         point.SHA,
			Message:     point.Message,
			CommittedAt: point.CommittedAt.UTC(),
		})
	}
	now := time.Now().UTC()
	overview.TimelineUpdatedAt = &now
}

// listDisplayReleases returns up to limit of the newest published releases. When
// drafts leave too few in the first ten entries, it reads the first hundred once
// and returns what those hold. Finding none there is an error, because the
// repository can still have published releases further down.
func listDisplayReleases(
	ctx context.Context, client Client, repo RepoRef, limit int,
) ([]*gh.RepositoryRelease, error) {
	var selected []*gh.RepositoryRelease
	for _, perPage := range []int{10, 100} {
		releases, more, err := client.ListReleases(ctx, repo.Owner, repo.Name, perPage)
		if err != nil {
			return nil, err
		}
		selected = displayReleases(releases, limit)
		if len(selected) == limit || !more {
			return selected, nil
		}
	}
	if len(selected) == 0 {
		return nil, platform.ErrPageLimit
	}
	return selected, nil
}

func displayReleases(
	releases []*gh.RepositoryRelease,
	limit int,
) []*gh.RepositoryRelease {
	if limit < 1 {
		limit = 1
	}
	out := make([]*gh.RepositoryRelease, 0, limit)
	for _, release := range releases {
		if release == nil || release.GetDraft() || release.GetTagName() == "" {
			continue
		}
		out = append(out, release)
		if len(out) == limit {
			return out
		}
	}
	return out
}

func displayTags(
	tags []*gh.RepositoryTag,
	limit int,
) []*gh.RepositoryTag {
	if limit < 1 {
		limit = 1
	}
	out := make([]*gh.RepositoryTag, 0, limit)
	for _, tag := range tags {
		if tag == nil || tag.GetName() == "" {
			continue
		}
		out = append(out, tag)
		if len(out) == limit {
			return out
		}
	}
	return out
}

// Keep recent releases in publication order, but compare every listed version.
// Fall back to publication order if stable tags cannot all be compared.
func displayPlatformReleases(releases []platform.Release, limit int) ([]platform.Release, platform.Release) {
	if limit < 1 {
		limit = 1
	}
	out := make([]platform.Release, 0, limit)
	var newestStable, latest platform.Release
	var highest string
	var unversioned bool
	for _, release := range releases {
		if release.TagName == "" {
			continue
		}
		version := "v" + strings.TrimPrefix(release.TagName, "v")
		if len(out) < limit {
			out = append(out, release)
		}
		if release.Prerelease || semver.Prerelease(version) != "" {
			continue
		}
		if newestStable.TagName == "" {
			newestStable = release
		}
		if !semver.IsValid(version) {
			unversioned = true
		} else if semver.Compare(version, highest) > 0 {
			latest, highest = release, version
		}
	}
	if unversioned {
		latest = newestStable
	} else if latest.TagName == "" && len(out) > 0 {
		latest = out[0]
	}
	return out, latest
}

func displayPlatformTags(tags []platform.Tag, limit int) []platform.Tag {
	if limit < 1 {
		limit = 1
	}
	out := make([]platform.Tag, 0, limit)
	for _, tag := range tags {
		if tag.Name == "" {
			continue
		}
		out = append(out, tag)
		if len(out) == limit {
			return out
		}
	}
	return out
}

func repoReleaseFromGitHub(release *gh.RepositoryRelease) db.RepoRelease {
	out := db.RepoRelease{
		TagName:         release.GetTagName(),
		Name:            release.GetName(),
		URL:             sanitizeURL(release.GetHTMLURL()),
		TargetCommitish: release.GetTargetCommitish(),
		Prerelease:      release.GetPrerelease(),
	}
	publishedAt := release.GetPublishedAt().Time
	if !publishedAt.IsZero() {
		publishedAt = publishedAt.UTC()
		out.PublishedAt = &publishedAt
	}
	return out
}

func repoReleaseFromPlatform(release platform.Release) db.RepoRelease {
	out := db.RepoRelease{
		TagName:         release.TagName,
		Name:            release.Name,
		URL:             sanitizeURL(release.URL),
		TargetCommitish: release.TargetCommitish,
		Prerelease:      release.Prerelease,
	}
	if release.PublishedAt != nil && !release.PublishedAt.IsZero() {
		publishedAt := release.PublishedAt.UTC()
		out.PublishedAt = &publishedAt
	}
	return out
}

func repoReleaseFromTag(platformHost, owner, repo string, tag *gh.RepositoryTag) db.RepoRelease {
	host := platformHost
	if host == "" {
		host = "github.com"
	}
	tagName := tag.GetName()
	return db.RepoRelease{
		TagName:         tagName,
		Name:            tagName,
		URL:             "https://" + host + "/" + owner + "/" + repo + "/tree/" + url.PathEscape(tagName),
		TargetCommitish: tag.GetCommit().GetSHA(),
	}
}

func repoReleaseFromPlatformTag(tag platform.Tag) db.RepoRelease {
	return db.RepoRelease{
		TagName:         tag.Name,
		Name:            tag.Name,
		URL:             sanitizeURL(tag.URL),
		TargetCommitish: tag.SHA,
	}
}
