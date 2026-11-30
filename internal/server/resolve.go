/*
Copyright 2026-present SonoLink.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sonolink/arbiterer/internal/discord"
	"github.com/sonolink/arbiterer/internal/github"
	"github.com/sonolink/arbiterer/internal/storage"
)

const maxRequestBytes = 1 << 20

type resolveRequest struct {
	GitHubUserID      string `json:"github_user_id"`
	IssueNumber       int64  `json:"issue_number"`        // GitHub's API addresses PRs as issues.
	SkipLinkedComment bool   `json:"skip_linked_comment"` // Whether to post a comment if the contributor is already linked.
	MaxLinkAge        string `json:"max_link_age"`        // How long a link stays valid, such as "24h" or "7d".
}

// parseMaxLinkAge parses how long a link stays valid. It accepts a whole
// number of hours, such as "24h", or days, such as "7d". An empty value
// disables the limit.
func parseMaxLinkAge(value string) (time.Duration, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return 0, nil
	}

	const usage = `max-link-age must be a whole number of hours or days, for example "24h" or "7d"`

	unit := value[len(value)-1]
	if unit != 'h' && unit != 'd' {
		return 0, errors.New(usage)
	}

	if value[0] < '0' || value[0] > '9' {
		return 0, errors.New(usage)
	}

	n, err := strconv.ParseInt(value[:len(value)-1], 10, 64)
	if err != nil || n <= 0 {
		return 0, errors.New(usage)
	}

	duration := time.Hour
	if unit == 'd' {
		duration = 24 * time.Hour
	}

	if n > math.MaxInt64/int64(duration) {
		return 0, errors.New(usage)
	}

	return time.Duration(n) * duration, nil
}

type resolveStatus string

const (
	statusLinked   resolveStatus = "linked"
	statusUnlinked resolveStatus = "unlinked"
	statusRevoked  resolveStatus = "revoked"
	statusExpired  resolveStatus = "expired"

	// statusNotAMember means the account is linked but not in the requested
	// guild. Only /v1/discord/member serves it.
	statusNotAMember resolveStatus = "not_a_member"
)

type resolveResponse struct {
	Status            resolveStatus   `json:"status"`
	User              json.RawMessage `json:"user,omitempty"`
	LinkURL           string          `json:"link_url,omitempty"`
	ClosedByArbiterer bool            `json:"closed_by_arbiterer,omitempty"`

	// AppInstallURL is set when the app is not installed on the repository, so
	// it could not post the setup comment.
	AppInstallURL string `json:"app_install_url,omitempty"`
}

// linkURL builds the link a contributor follows to connect their accounts,
// carrying a sealed, short-lived bearer token.
func (s *Server) linkURL(lt linkToken) (string, error) {
	token, err := s.sealLinkToken(lt, linkTokenAAD)
	if err != nil {
		return "", fmt.Errorf("building link url: %w", err)
	}

	u := url.URL{
		Path: linkPath,
		RawQuery: url.Values{
			tokenParam: {token},
		}.Encode(),
	}

	return strings.TrimSuffix(s.cfg.PublicURL, "/") + u.RequestURI(), nil
}

const (
	aadFieldAccess  = "access"
	aadFieldRefresh = "refresh"
)

// tokenAAD builds the additional data that binds a sealed token to the row and
// column holding it. Sealing and opening a token must use the same value.
func tokenAAD(discordUserID int64, field string) []byte {
	return []byte(strconv.FormatInt(discordUserID, 10) + ":" + field)
}

// errReauthRequired reports that the stored Discord grant can no longer be
// used, so the user has to authorize again.
var errReauthRequired = errors.New("server: discord grant is no longer usable")

const (
	// refreshSkew is how early a token is treated as expired, absorbing clock differences and
	// the round trip to Discord.
	refreshSkew = time.Minute

	// tokenStoreTimeout bounds the write that persists refreshed tokens, which
	// must outlive the request that triggered it.
	tokenStoreTimeout = 5 * time.Second

	// tokenStoreAttempts is how many times a refreshed token is stored before the
	// grant is treated as lost.
	tokenStoreAttempts = 3

	// tokenStoreBackoff is the wait after the first failed store, doubling with
	// each further attempt.
	tokenStoreBackoff = 50 * time.Millisecond

	// rotationPolls is how many times a losing refresh re-reads the stored grant
	// before concluding it really is revoked.
	rotationPolls = 4

	// rotationPollDelay is how long to wait between those re-reads.
	rotationPollDelay = 75 * time.Millisecond

	// refreshAttempts bounds a resolve that keeps losing the rotation race.
	refreshAttempts = 3
)

// openAccessToken unseals the access token stored for a Discord account.
func (s *Server) openAccessToken(user *storage.DiscordUser) (string, error) {
	accessToken, err := s.storageSealer.Open(
		user.EncryptedAccessToken,
		tokenAAD(user.ID, aadFieldAccess),
	)
	if err != nil {
		return "", fmt.Errorf("opening access token: %w", err)
	}

	return string(accessToken), nil
}

func (s *Server) accessToken(ctx context.Context, user *storage.DiscordUser) (string, error) {
	if time.Until(user.TokenExpiresAt) > refreshSkew {
		return s.openAccessToken(user)
	}

	return s.refreshedAccessToken(ctx, user)
}

// refreshedAccessToken exchanges the stored refresh token for a new grant.
// https://github.com/discord/discord-api-docs/issues/5942
func (s *Server) refreshedAccessToken(ctx context.Context, user *storage.DiscordUser) (string, error) {
	for attempt := 1; ; attempt++ {
		refreshToken, err := s.storageSealer.Open(
			user.EncryptedRefreshToken,
			tokenAAD(user.ID, aadFieldRefresh),
		)
		if err != nil {
			return "", fmt.Errorf("opening refresh token: %w", err)
		}

		token, err := s.discordClient.Refresh(ctx, string(refreshToken))
		if err == nil {
			return s.storeRefreshedGrant(ctx, user, token)
		}

		// Only invalid_grant means the stored grant is no longer usable. The
		// other OAuth error codes report a misconfigured client, which is our
		// problem, not the user's.
		var oauthErr *discord.OAuthError
		if !errors.As(err, &oauthErr) || oauthErr.Code != "invalid_grant" {
			return "", fmt.Errorf("refreshing token: %w", err)
		}

		if attempt >= refreshAttempts {
			return "", errReauthRequired
		}

		rotated, err := s.readRotatedUser(ctx, user)
		if errors.Is(err, storage.ErrNotFound) {
			return "", errReauthRequired
		}

		if err != nil {
			return "", fmt.Errorf("re-reading discord user: %w", err)
		}

		if rotated == nil {
			return "", errReauthRequired
		}

		s.logger.Info(
			"concurrent token refresh detected, adopting the rotated grant",
			"discord_user_id", user.ID,
			"attempt", attempt+1,
		)

		*user = *rotated
		if time.Until(user.TokenExpiresAt) > refreshSkew {
			return s.openAccessToken(user)
		}

		continue
	}
}

// readRotatedUser re-reads a Discord account, returning it if a concurrent
// resolve rotated its grant and nil if it did not.
func (s *Server) readRotatedUser(
	ctx context.Context,
	stale *storage.DiscordUser,
) (*storage.DiscordUser, error) {
	for range rotationPolls {
		current, err := s.store.DiscordUserByID(ctx, stale.ID)
		if err != nil {
			return nil, err
		}

		if !bytes.Equal(current.EncryptedRefreshToken, stale.EncryptedRefreshToken) {
			return current, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(rotationPollDelay):
		}
	}

	return nil, nil
}

// storeRefreshedGrant seals a newly issued grant, stores it against the user,
// and returns its access token.
func (s *Server) storeRefreshedGrant(
	ctx context.Context,
	user *storage.DiscordUser,
	token *discord.Token,
) (string, error) {
	sealedAccessToken, err := s.storageSealer.Seal(
		[]byte(token.AccessToken),
		tokenAAD(user.ID, aadFieldAccess),
	)
	if err != nil {
		return "", fmt.Errorf("sealing access token: %w", err)
	}

	sealedRefreshToken, err := s.storageSealer.Seal(
		[]byte(token.RefreshToken),
		tokenAAD(user.ID, aadFieldRefresh),
	)
	if err != nil {
		return "", fmt.Errorf("sealing refresh token: %w", err)
	}

	user.EncryptedAccessToken = sealedAccessToken
	user.EncryptedRefreshToken = sealedRefreshToken
	user.TokenExpiresAt = token.ExpiresAt

	// Discord has already invalidated the token this grant replaced, so the
	// write has to outlive the request that triggered it.
	storeCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		tokenStoreTimeout,
	)
	defer cancel()

	if err := s.storeRefreshedTokens(storeCtx, user); err != nil {
		return "", err
	}

	return token.AccessToken, nil
}

// storeRefreshedTokens persists refreshed credentials, retrying transient
// failures. Losing this write costs the user their grant, since Discord has
// already invalidated the token it replaced.
func (s *Server) storeRefreshedTokens(ctx context.Context, user *storage.DiscordUser) error {
	err := retry(ctx, tokenStoreAttempts, tokenStoreBackoff, func() error {
		err := s.store.UpdateDiscordUserTokens(ctx, user)

		// The row is gone, so the same update can only ever find nothing.
		if errors.Is(err, storage.ErrNotFound) {
			return permanent(err)
		}

		return err
	})
	if err == nil {
		return nil
	}

	s.logger.Error(
		"lost refreshed discord tokens",
		"discord_user_id", user.ID,
		"error", err,
	)

	return fmt.Errorf("storing refreshed tokens: %w", err)
}

// resolveUser reads the Discord user record behind a linked GitHub account. A
// grant that no longer works is reported as revoked so the caller learns the
// link has to be remade.
func (s *Server) resolveUser(
	ctx context.Context,
	user *storage.DiscordUser,
	lt linkToken,
) (resolveResponse, error) {
	accessToken, err := s.accessToken(ctx, user)
	if err != nil {
		if errors.Is(err, errReauthRequired) {
			return s.revokedResponse(lt)
		}

		return resolveResponse{}, err
	}

	me, err := s.discordClient.Me(ctx, accessToken)
	if err != nil {
		var apiErr *discord.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
			return s.revokedResponse(lt)
		}

		return resolveResponse{}, fmt.Errorf("fetching discord user: %w", err)
	}

	return resolveResponse{Status: statusLinked, User: me.Raw}, nil
}

// linkResponse builds a response that points the user at the linking flow.
func (s *Server) linkResponse(status resolveStatus, lt linkToken) (resolveResponse, error) {
	linkURL, err := s.linkURL(lt)
	if err != nil {
		return resolveResponse{}, err
	}

	return resolveResponse{
		Status:  status,
		LinkURL: linkURL,
	}, nil
}

// revokedResponse builds the response served when a Discord grant is unusable.
func (s *Server) revokedResponse(lt linkToken) (resolveResponse, error) {
	return s.linkResponse(statusRevoked, lt)
}

// resolveLinkedUser reads the Discord account behind a link, reporting it as
// expired when it is older than maxLinkAge.
func (s *Server) resolveLinkedUser(
	ctx context.Context,
	user *storage.DiscordUser,
	lt linkToken,
	maxLinkAge time.Duration,
) (resolveResponse, error) {
	if maxLinkAge > 0 && time.Since(user.LinkedAt) > maxLinkAge {
		s.logger.Info(
			"account link is older than allowed",
			"github_user_id", lt.GitHubUserID,
			"repository", lt.Repository,
			"repository_id", lt.RepositoryID,
			"issue_number", lt.IssueNumber,
			"linked_at", user.LinkedAt,
			"max_age", maxLinkAge,
		)

		return s.linkResponse(statusExpired, lt)
	}

	return s.resolveUser(ctx, user, lt)
}

func (s *Server) handleDiscordResolve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	claims, ok := s.verifyBearer(w, r)
	if !ok {
		return
	}

	var req resolveRequest
	if !s.decodeBody(w, r, &req) {
		return
	}

	if req.GitHubUserID == "" {
		s.writeProblem(w, r, http.StatusBadRequest, "github_user_id is required")
		return
	}

	maxLinkAge, err := parseMaxLinkAge(req.MaxLinkAge)
	if err != nil {
		s.writeProblem(w, r, http.StatusBadRequest, err.Error())
		return
	}

	user, err := s.store.DiscordUserByConnection(
		ctx,
		req.GitHubUserID,
		claims.RepositoryID,
	)

	lt := linkToken{
		GitHubUserID:      req.GitHubUserID,
		RepositoryID:      claims.RepositoryID,
		Repository:        claims.Repository,
		IssueNumber:       req.IssueNumber,
		SkipLinkedComment: req.SkipLinkedComment,
	}

	var resp resolveResponse

	switch {
	case errors.Is(err, storage.ErrNotFound):
		linkURL, err := s.linkURL(lt)
		if err != nil {
			s.logger.Error("building link url", "error", err)
			s.writeProblem(w, r, http.StatusInternalServerError, "internal error")
			return
		}

		resp = resolveResponse{
			Status:  statusUnlinked,
			LinkURL: linkURL,
		}
	case err != nil:
		s.logger.Error("looking up connection", "error", err)
		s.writeProblem(w, r, http.StatusInternalServerError, "internal error")

		return
	default:
		resp, err = s.resolveLinkedUser(ctx, user, lt, maxLinkAge)
		if err != nil {
			s.logger.Error("resolving linked user", "error", err)
			s.writeProblem(w, r, http.StatusInternalServerError, "internal error")

			return
		}
	}

	if resp.Status == statusLinked {
		closed, err := s.store.AutoClosedPullRequest(ctx, claims.RepositoryID, req.IssueNumber)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			s.logger.Error("reading auto-closed record", "error", err, "issue_number", req.IssueNumber)
		} else {
			resp.ClosedByArbiterer = closed != nil
		}
	}

	if err := s.syncSetupComment(
		ctx,
		claims.RepositoryID,
		claims.Repository,
		req.IssueNumber,
		commentStatus(resp.Status),
		resp.LinkURL,
		!req.SkipLinkedComment,
	); err != nil {
		s.logSetupCommentError(err)

		if errors.Is(err, github.ErrAppNotInstalled) {
			resp.AppInstallURL = s.appInstallURL(ctx, claims)
		}
	}

	s.recordPullRequestRun(ctx, claims, req.IssueNumber)
	s.recordPendingRerun(ctx, claims, req.IssueNumber, resp.Status)

	s.writeJSON(w, http.StatusOK, resp)
}

// recordPullRequestRun remembers the run that verified the pull request, so a
// later /arbiterer recheck can rerun it.
func (s *Server) recordPullRequestRun(
	ctx context.Context,
	claims *github.Claims,
	issueNumber int64,
) {
	if issueNumber == 0 || claims.RunID == 0 {
		return
	}

	if err := s.store.UpsertPullRequestRun(
		ctx,
		claims.RepositoryID,
		issueNumber,
		claims.RunID,
	); err != nil {
		s.logger.Error(
			"recording pull request run",
			"error", err,
			"repository", claims.Repository,
			"issue_number", issueNumber,
			"run_id", claims.RunID,
		)
	}
}

// recordPendingRerun stores the job to re-run once an unlinked author links, or
// clears it when the author is linked.
func (s *Server) recordPendingRerun(
	ctx context.Context,
	claims *github.Claims,
	issueNumber int64,
	status resolveStatus,
) {
	if issueNumber == 0 {
		return
	}

	if status == statusLinked {
		if err := s.store.ClearSetupCommentRerunJob(ctx, claims.RepositoryID, issueNumber); err != nil {
			s.logger.Error(
				"clearing pending rerun",
				"error", err,
				"repository", claims.Repository,
				"issue_number", issueNumber,
			)
		}

		return
	}

	if claims.CheckRunID == 0 {
		return
	}

	if err := s.store.SetSetupCommentRerunJob(
		ctx,
		claims.RepositoryID,
		issueNumber,
		claims.CheckRunID,
	); err != nil {
		s.logger.Error(
			"recording pending rerun",
			"error", err,
			"repository", claims.Repository,
			"issue_number", issueNumber,
		)
	}
}

// appInstallURL returns the page where a maintainer installs the app on the
// token's repository, or an empty string when it cannot be built.
func (s *Server) appInstallURL(ctx context.Context, claims *github.Claims) string {
	installURL, err := s.githubClient.InstallURL(ctx, claims.RepositoryOwnerID, claims.RepositoryID)
	if err != nil {
		s.logger.Error("building app install url", "error", err)
		return ""
	}

	return installURL
}
