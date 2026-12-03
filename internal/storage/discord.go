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

package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrDiscordAlreadyLinked reports that the Discord account is already linked to
// a different GitHub user in the repository.
var ErrDiscordAlreadyLinked = errors.New("storage: discord account already linked to another github user")

// DiscordUser is a linked Discord account.
type DiscordUser struct {
	ID                    int64
	EncryptedAccessToken  []byte
	EncryptedRefreshToken []byte
	TokenExpiresAt        time.Time
	LinkedAt              time.Time
}

// DiscordUserByConnection returns the Discord user connected to the given GitHub user
// within the given repository, or ErrNotFound when no user is connected.
func (s *Store) DiscordUserByConnection(
	ctx context.Context,
	githubUserID string,
	repositoryID int64,
) (*DiscordUser, error) {
	const query = `
		SELECT du.id, du.encrypted_access_token, du.encrypted_refresh_token, du.token_expires_at, c.linked_at
		FROM github_discord_connections c
		JOIN discord_users du ON du.id = c.discord_user_id
		WHERE c.github_user_id = $1 AND c.repository_id = $2`

	var user DiscordUser

	err := s.pool.QueryRow(ctx, query, githubUserID, repositoryID).Scan(
		&user.ID,
		&user.EncryptedAccessToken,
		&user.EncryptedRefreshToken,
		&user.TokenExpiresAt,
		&user.LinkedAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("storage: discord user by connection: %w", err)
	}

	return &user, nil
}

// DiscordUserByID returns the Discord account with the given ID, or ErrNotFound
// when no such account exists.
func (s *Store) DiscordUserByID(ctx context.Context, id int64) (*DiscordUser, error) {
	const query = `
		SELECT id, encrypted_access_token, encrypted_refresh_token, token_expires_at
		FROM discord_users
		WHERE id = $1`

	var user DiscordUser

	err := s.pool.QueryRow(ctx, query, id).Scan(
		&user.ID,
		&user.EncryptedAccessToken,
		&user.EncryptedRefreshToken,
		&user.TokenExpiresAt,
	)

	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("storage: discord user by id: %w", err)
	}

	return &user, nil
}

// UpdateDiscordUserTokens replaces the stored credentials of a Discord account with the
// ones held by the user.
func (s *Store) UpdateDiscordUserTokens(ctx context.Context, user *DiscordUser) error {
	const query = `
		UPDATE discord_users
		SET encrypted_access_token = $1,
			encrypted_refresh_token = $2,
			token_expires_at = $3
		WHERE id = $4
		`

	tag, err := s.pool.Exec(
		ctx,
		query,
		user.EncryptedAccessToken,
		user.EncryptedRefreshToken,
		user.TokenExpiresAt,
		user.ID,
	)
	if err != nil {
		return fmt.Errorf("storage: update discord tokens: %w", err)
	}

	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return nil
}

// LinkGitHubDiscord connects a GitHub user to a Discord account.
func (s *Store) LinkGitHubDiscord(
	ctx context.Context,
	githubUserID string,
	repositoryID int64,
	user *DiscordUser,
) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("storage: link github discord: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	const upsertUserQuery = `
		INSERT INTO discord_users (id, encrypted_access_token, encrypted_refresh_token, token_expires_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE
		SET encrypted_access_token = EXCLUDED.encrypted_access_token,
			encrypted_refresh_token = EXCLUDED.encrypted_refresh_token,
			token_expires_at = EXCLUDED.token_expires_at
	`
	if _, err := tx.Exec(
		ctx,
		upsertUserQuery,
		user.ID,
		user.EncryptedAccessToken,
		user.EncryptedRefreshToken,
		user.TokenExpiresAt,
	); err != nil {
		return fmt.Errorf("storage: link github discord: %w", err)
	}

	const upsertConnectionQuery = `
		INSERT INTO github_discord_connections (github_user_id, discord_user_id, repository_id, linked_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (github_user_id, repository_id) DO UPDATE
		SET discord_user_id = EXCLUDED.discord_user_id, linked_at = EXCLUDED.linked_at
	`
	if _, err := tx.Exec(ctx, upsertConnectionQuery, githubUserID, user.ID, repositoryID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique violation
			return ErrDiscordAlreadyLinked
		}

		return fmt.Errorf("storage: link github discord: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("storage: link github discord: %w", err)
	}

	return nil
}

// UnlinkGitHubUser removes the GitHub user's connection in the repository and
// returns the Discord users removed with it.
func (s *Store) UnlinkGitHubUser(ctx context.Context, githubUserID string, repositoryID int64) ([]DiscordUser, error) {
	users, err := s.deleteConnections(ctx, githubUserID, &repositoryID)
	if err != nil {
		return nil, fmt.Errorf("storage: unlink github user: %w", err)
	}

	return users, nil
}

// DeleteGitHubUser removes the GitHub user's connections in every repository
// and returns the Discord users removed with them.
func (s *Store) DeleteGitHubUser(ctx context.Context, githubUserID string) ([]DiscordUser, error) {
	users, err := s.deleteConnections(ctx, githubUserID, nil)
	if err != nil {
		return nil, fmt.Errorf("storage: delete github user: %w", err)
	}

	return users, nil
}

// deleteConnections removes the GitHub user's connections, in repositoryID
// when it is set, and returns the Discord users left without a connection,
// which it removes too.
func (s *Store) deleteConnections(ctx context.Context, githubUserID string, repositoryID *int64) ([]DiscordUser, error) {
	// The outer DELETE still sees the removed rows, so they are excluded by id.
	const query = `
		WITH removed AS (
			DELETE FROM github_discord_connections
			WHERE github_user_id = $1
				AND ($2::BIGINT IS NULL OR repository_id = $2)
			RETURNING id, discord_user_id
		), orphans AS (
			DELETE FROM discord_users du
			WHERE du.id IN (SELECT discord_user_id FROM removed)
				AND NOT EXISTS (
					SELECT 1
					FROM github_discord_connections c
					WHERE c.discord_user_id = du.id
						AND c.id NOT IN (SELECT id FROM removed)
				)
			RETURNING du.id, du.encrypted_access_token, du.encrypted_refresh_token, du.token_expires_at
		)
		SELECT id, encrypted_access_token, encrypted_refresh_token, token_expires_at FROM orphans`

	rows, err := s.pool.Query(ctx, query, githubUserID, repositoryID)
	if err != nil {
		return nil, err
	}

	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (DiscordUser, error) {
		var user DiscordUser
		err := row.Scan(
			&user.ID,
			&user.EncryptedAccessToken,
			&user.EncryptedRefreshToken,
			&user.TokenExpiresAt,
		)

		return user, err
	})
}
