// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package activities

import (
	"context"

	"xorm.io/builder"
)

type statisticScope struct {
	excludePrivateAreas bool
}

func GetMetricsStatistic(ctx context.Context) Statistic {
	return getStatistic(ctx, statisticScope{excludePrivateAreas: true})
}

func (s statisticScope) repositories(column string) builder.Cond {
	if !s.excludePrivateAreas {
		return builder.NewCond()
	}
	return builder.NotIn(column, builder.Select("hidden_repo_id").From("branchroom_area"))
}

func (s statisticScope) related(column, table string) builder.Cond {
	if !s.excludePrivateAreas {
		return builder.NewCond()
	}
	hidden := builder.Select("hidden_repo_id").From("branchroom_area")
	return builder.NotIn(column, builder.Select("id").From(table).Where(builder.In("repo_id", hidden)))
}
