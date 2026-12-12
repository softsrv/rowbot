package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/softsrv/rowbot/internal/db"
)

// UserService handles user-related business logic.
type UserService struct {
	q *db.Queries
}

// NewUserService constructs a UserService.
func NewUserService(q *db.Queries) *UserService {
	return &UserService{q: q}
}

// ListSessions returns all active refresh tokens for a user.
func (s *UserService) ListSessions(ctx context.Context, userID uuid.UUID) ([]db.RefreshToken, error) {
	sessions, err := s.q.ListActiveRefreshTokensByUserID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return sessions, nil
}

// DeleteAccount permanently deletes the user and all associated data via cascade.
func (s *UserService) DeleteAccount(ctx context.Context, userID uuid.UUID) error {
	if err := s.q.DeleteUserByID(ctx, userID); err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	return nil
}

// SetSetupProgress persists which step of the dashboard onboarding wizard
// the user is on (1-4), or 5 once they've finished and the wizard should
// never be shown again.
func (s *UserService) SetSetupProgress(ctx context.Context, userID uuid.UUID, progress int32) error {
	if err := s.q.SetSetupProgress(ctx, db.SetSetupProgressParams{ID: userID, SetupProgress: progress}); err != nil {
		return fmt.Errorf("set setup progress: %w", err)
	}
	return nil
}

// RevokeSession revokes a specific refresh token, enforcing ownership.
// It returns the revoked token so the caller can determine whether it was the
// caller's own active session.
func (s *UserService) RevokeSession(ctx context.Context, userID, tokenID uuid.UUID) (db.RefreshToken, error) {
	rt, err := s.q.GetRefreshTokenByID(ctx, tokenID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.RefreshToken{}, ErrTokenNotFound
		}
		return db.RefreshToken{}, fmt.Errorf("get session: %w", err)
	}

	// Authorization check: the token must belong to the requesting user.
	if rt.UserID != userID {
		return db.RefreshToken{}, ErrForbidden
	}

	return rt, s.q.RevokeRefreshToken(ctx, tokenID)
}
