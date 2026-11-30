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
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sonolink/arbiterer/internal/github"
	"github.com/sonolink/arbiterer/internal/storage"
)

// setupStep is one step a contributor has to complete before the check passes.
type setupStep struct {
	text string
	done bool
}

// commentStatus is the status the setup comment reports to the PR author.
type commentStatus string

const (
	// commentGitHubVerified marks a contributor who signed in with GitHub but
	// has not yet authorized Discord. It is never served by resolve.
	commentGitHubVerified commentStatus = "github_verified"

	commentUnlinked commentStatus = "unlinked"
	commentLinked   commentStatus = "linked"
	commentPassed   commentStatus = "passed"

	commentRevoked     commentStatus = "revoked"
	commentExpired     commentStatus = "expired"
	commentRulesFailed commentStatus = "rules_failed"

	// commentRechecking and commentDeleted follow the author's Recheck and
	// Delete my data links.
	commentRechecking commentStatus = "rechecking"
	commentDeleted    commentStatus = "deleted"
)

// setupSteps lists the steps a contributor must complete and links the next open step to linkURL.
func setupSteps(status commentStatus, linkURL string) []setupStep {
	authorizeGitHub := setupStep{text: "Authorize GitHub"}
	authorizeDiscord := setupStep{text: "Authorize Discord"}

	switch status {
	case commentLinked, commentPassed, commentRechecking:
		// Nothing left to do; the comment confirms the link or clears an earlier ask.
		authorizeGitHub.done = true
		authorizeDiscord.done = true
	case commentGitHubVerified:
		// Resumes at the Discord step via the cookie set in the GitHub callback.
		authorizeGitHub.done = true
		authorizeDiscord.text = fmt.Sprintf("[%s](%s)", authorizeDiscord.text, linkURL)
	default:
		// commentUnlinked, commentRevoked, commentExpired, and anything new
		// start at GitHub.
		authorizeGitHub.text = fmt.Sprintf("[%s](%s)", authorizeGitHub.text, linkURL)
	}

	return []setupStep{authorizeGitHub, authorizeDiscord}
}

// formatCommentBody renders the setup comment for a contributor, followed by
// its action links.
func formatCommentBody(author string, status commentStatus, linkURL, rulesURL string, actions commentActions) string {
	return formatCommentText(author, status, linkURL, rulesURL) + formatCommentActions(actions)
}

// formatCommentActions renders the action links as badges on one line.
func formatCommentActions(actions commentActions) string {
	var links []string

	for _, link := range []struct {
		url   string
		icon  string
		label string
	}{
		{actions.Recheck, "recheck.svg", "Recheck"},
		{actions.Unlink, "unlink.svg", "Unlink"},
		{actions.Delete, "delete.svg", "Delete my data"},
	} {
		if link.url == "" {
			continue
		}

		// The icon already shows the label, so it only goes in the alt text.
		badge := fmt.Sprintf(`<img src=%q alt=%q height="28">`, actions.IconBase+link.icon, link.label)
		links = append(links, fmt.Sprintf("[%s](%s)", badge, link.url))
	}

	if len(links) == 0 {
		return ""
	}

	return "\n\n" + strings.Join(links, " ")
}

// formatCommentText renders the setup comment for a contributor, with completed
// steps struck through and the rules linked when they failed.
func formatCommentText(author string, status commentStatus, linkURL, rulesURL string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "@%s, ", author)

	switch status {
	case commentLinked:
		b.WriteString("your GitHub and Discord accounts are linked. Arbiterer is finishing the check. If this comment hasn't updated in a few minutes, use Recheck to try again.")
	case commentPassed:
		b.WriteString("you're all set — this pull request passes the check.")
	case commentRevoked:
		b.WriteString("your Discord link was revoked. Please follow these steps to link it again:")
	case commentExpired:
		b.WriteString("your Discord link has expired. Please follow these steps to link it again:")
	case commentRechecking:
		b.WriteString("Arbiterer is rechecking this pull request. If this comment hasn't updated in a few minutes, use Recheck to try again.")
	case commentDeleted:
		b.WriteString("your Discord <=> GitHub link has been deleted. Please follow these steps to link your accounts again:")
	case commentRulesFailed:
		b.WriteString("you didn't satisfy ")

		if rulesURL != "" {
			fmt.Fprintf(&b, "[the pre-defined rules](%s)", rulesURL)
		} else {
			b.WriteString("the pre-defined rules")
		}

		b.WriteString(".")

		if linkURL != "" {
			fmt.Fprintf(&b, " [See the failed run](%s).", linkURL)
		}

		return b.String()
	default:
		b.WriteString("please follow these steps to continue:")
	}

	steps := setupSteps(status, linkURL)

	remaining := false
	for _, step := range steps {
		if !step.done {
			remaining = true
			break
		}
	}

	if !remaining {
		return b.String()
	}

	b.WriteString("\n")

	for i, step := range steps {
		text := step.text
		if step.done {
			text = "~~" + text + "~~"
		}

		fmt.Fprintf(&b, "\n%d. %s", i+1, text)
	}

	return b.String()
}

// setupCommentNeedsWrite reports whether the setup comment has to be posted or
// updated. A linked or passing contributor needs no comment unless an earlier
// one asked them to act or has opted in to a comment, and a comment without a
// link to refresh only changes with the status.
func setupCommentNeedsWrite(
	stored *storage.SetupComment,
	status commentStatus,
	linkURL string,
	commentOnLinked bool,
) bool {
	if stored == nil {
		return (status != commentLinked && status != commentPassed) || commentOnLinked
	}

	if status == commentLinked && linkURL == "" &&
		(stored.Status == string(commentPassed) || stored.Status == string(commentRulesFailed)) {
		return false
	}

	return stored.Status != string(status) || linkURL != ""
}

// syncSetupComment reconciles the comment telling a contributor what to do.
func (s *Server) syncSetupComment(
	ctx context.Context,
	repositoryID int64,
	repo string,
	issueNumber int64,
	status commentStatus,
	linkURL string,
	commentOnLinked bool,
) error {
	return s.syncSetupCommentWithToken(
		ctx,
		"",
		repositoryID,
		repo,
		issueNumber,
		status,
		linkURL,
		"",
		commentOnLinked,
	)
}

// syncSetupCommentWithToken reconciles the setup comment using token when it is
// given, creating an installation token otherwise.
func (s *Server) syncSetupCommentWithToken(
	ctx context.Context,
	token string,
	repositoryID int64,
	repo string,
	issueNumber int64,
	status commentStatus,
	linkURL string,
	rulesURL string,
	commentOnLinked bool,
) error {
	if issueNumber == 0 {
		return nil
	}

	stored, err := s.store.SetupCommentByPullRequest(ctx, repositoryID, issueNumber)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return fmt.Errorf("looking up setup comment: %w", err)
	}

	if !setupCommentNeedsWrite(stored, status, linkURL, commentOnLinked) {
		return nil
	}

	if token == "" {
		token, err = s.githubClient.CreateInstallationToken(ctx, repositoryID, repo)
		if err != nil {
			return fmt.Errorf("creating installation token: %w", err)
		}
	}

	body, err := s.setupCommentBody(ctx, token, repositoryID, repo, issueNumber, status, linkURL, rulesURL)
	if err != nil {
		return err
	}

	comment := &storage.SetupComment{
		RepositoryID: repositoryID,
		IssueNumber:  issueNumber,
		Status:       string(status),
	}

	if stored != nil {
		comment.CommentID = stored.CommentID

		err := s.githubClient.UpdateComment(ctx, token, repo, stored.CommentID, body)

		var apiErr *github.APIError
		commentDeleted := errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound

		switch {
		case err == nil, commentDeleted && (status == commentLinked || status == commentPassed):
			return s.store.UpsertSetupComment(ctx, comment)
		case !commentDeleted:
			return fmt.Errorf("updating comment: %w", err)
		}
	}

	comment.CommentID, err = s.githubClient.CreateComment(ctx, token, repo, issueNumber, body)
	if err != nil {
		return fmt.Errorf("creating comment: %w", err)
	}

	return s.store.UpsertSetupComment(ctx, comment)
}

// setupCommentBody renders the setup comment for the pull request author.
func (s *Server) setupCommentBody(
	ctx context.Context,
	token string,
	repositoryID int64,
	repo string,
	issueNumber int64,
	status commentStatus,
	linkURL string,
	rulesURL string,
) (string, error) {
	author, err := s.githubClient.FetchIssueAuthor(ctx, token, repo, issueNumber)
	if err != nil {
		return "", fmt.Errorf("fetching issue author (%d): %w", issueNumber, err)
	}

	actions, err := s.commentActionsFor(status, repositoryID, repo, issueNumber, author.ID)
	if err != nil {
		return "", err
	}

	return formatCommentBody(author.Login, status, linkURL, rulesURL, actions), nil
}

// notifyPassed records that the author now passes the check. It updates only
// an existing setup comment: with comment-on-linked disabled, a passing run
// must not start commenting on authors who never needed instructions.
func (s *Server) notifyPassed(ctx context.Context, claims *github.Claims, issueNumber int64) {
	if _, err := s.store.SetupCommentByPullRequest(ctx, claims.RepositoryID, issueNumber); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return
		}

		s.logger.Error(
			"looking up setup comment",
			"error", err,
			"repository", claims.Repository,
			"issue_number", issueNumber,
		)

		return
	}

	if err := s.syncSetupComment(
		ctx,
		claims.RepositoryID,
		claims.Repository,
		issueNumber,
		commentPassed,
		"",
		false,
	); err != nil {
		s.logSetupCommentError(err)
	}
}

// notifyRulesFailed reconciles the setup comment to explain that the author did
// not satisfy the rules, reusing token when the caller already created one.
func (s *Server) notifyRulesFailed(
	ctx context.Context,
	claims *github.Claims,
	issueNumber int64,
	token string,
) {
	if err := s.syncSetupCommentWithToken(
		ctx,
		token,
		claims.RepositoryID,
		claims.Repository,
		issueNumber,
		commentRulesFailed,
		workflowRunURL(claims),
		s.rulesFileURL(ctx, token, claims),
		false,
	); err != nil {
		s.logSetupCommentError(err)
	}
}

// logSetupCommentError logs a failed comment sync. A missing app installation
// is the repository's setup to fix, not a server fault, so it only warns.
func (s *Server) logSetupCommentError(err error) {
	if errors.Is(err, github.ErrAppNotInstalled) {
		s.logger.Warn("skipping setup comment", "error", err)
		return
	}

	s.logger.Error("syncing setup comment", "error", err)
}
