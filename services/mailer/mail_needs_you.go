// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mailer

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
)

func isChangeRequest(ctx context.Context, comment *mailComment) (bool, error) {
	c := comment.Comment
	if c == nil || c.Type != issues_model.CommentTypeReview {
		return false, nil
	}
	// LoadReview would point the caller's review at this comment's issue, which has no repository loaded
	review, err := issues_model.GetReviewByID(ctx, c.ReviewID)
	if err != nil {
		return false, fmt.Errorf("isChangeRequest: %w", err)
	}
	return review.Type == issues_model.ReviewTypeReject, nil
}
