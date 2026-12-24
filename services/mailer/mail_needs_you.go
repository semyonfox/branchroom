// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package mailer

import (
	"context"
	"fmt"

	issues_model "gitea.dev/models/issues"
)

// needsPoster tells whether a comment waits for whoever opened the issue: changes were requested, or their question got a reply
func needsPoster(ctx context.Context, comment *mailComment) (bool, error) {
	c := comment.Comment
	if c == nil {
		return false, nil
	}
	switch c.Type {
	case issues_model.CommentTypeComment:
		if err := comment.Issue.LoadQuestion(ctx); err != nil {
			return false, fmt.Errorf("needsPoster: %w", err)
		}
		return comment.Issue.Question != nil, nil
	case issues_model.CommentTypeReview:
		// LoadReview would point the caller's review at this comment's issue, which has no repository loaded
		review, err := issues_model.GetReviewByID(ctx, c.ReviewID)
		if err != nil {
			return false, fmt.Errorf("needsPoster: %w", err)
		}
		return review.Type == issues_model.ReviewTypeReject, nil
	}
	return false, nil
}
