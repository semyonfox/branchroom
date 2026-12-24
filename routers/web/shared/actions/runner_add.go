// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	actions_module "gitea.dev/modules/actions"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	"gitea.dev/services/context"
)

// runnerJobLimits caps every job container, a workflow can ask for less but not more
const runnerJobLimits = "--memory=4g --memory-swap=4g --cpus=2 --pids-limit=4096"

// runnerConfig keeps the Docker socket out of jobs, the runner mounts it into every job container by default
const runnerConfig = `runner:
  capacity: 1 # jobs at the same time
container:
  docker_host: "-"
  options: "` + runnerJobLimits + `"
`

type runnerAddCommands struct {
	Docker, Systemd string
}

func newRunnerAddCommands(token string) *runnerAddCommands {
	release := actions_module.RunnerRelease
	instance := strings.TrimSuffix(setting.AppURL, "/")
	docker := fmt.Sprintf(`mkdir -p runner && cd runner
cat > config.yaml <<'EOF'
%sEOF
docker run -d --name runner --restart unless-stopped --privileged --memory 8g --cpus 4 \
  -e GITEA_INSTANCE_URL=%s \
  -e GITEA_RUNNER_REGISTRATION_TOKEN=%s \
  -e GITEA_RUNNER_NAME="$(hostname)" \
  -e GITEA_MAX_REG_ATTEMPTS=3 \
  -e CONFIG_FILE=/data/config.yaml \
  -v "$PWD:/data" -v runner-docker:/var/lib/docker \
  %s@%s
docker logs -f runner`, runnerConfig, instance, token, release.Image, release.ImageDigest)

	systemd := fmt.Sprintf(`case "$(uname -m)" in
  x86_64) ARCH=amd64 SHA=%s ;;
  aarch64) ARCH=arm64 SHA=%s ;;
  *) echo "no runner build for $(uname -m)" ;;
esac
curl -fsSL -o gitea-runner "%s"
echo "$SHA  gitea-runner" | sha256sum -c - && sudo install -m 0755 gitea-runner /usr/local/bin/gitea-runner
sudo useradd --system --home-dir /var/lib/gitea-runner --create-home --groups docker gitea-runner
sudo mkdir -p /etc/gitea-runner
sudo tee /etc/gitea-runner/config.yaml >/dev/null <<'EOF'
%sEOF
cd /var/lib/gitea-runner && sudo -u gitea-runner gitea-runner register --config /etc/gitea-runner/config.yaml \
  --instance %s --token %s --name "$(hostname)" --no-interactive
sudo tee /etc/systemd/system/gitea-runner.service >/dev/null <<'EOF'
[Unit]
Description=Actions runner
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/gitea-runner daemon --config /etc/gitea-runner/config.yaml
WorkingDirectory=/var/lib/gitea-runner
User=gitea-runner
Restart=on-failure
RestartSec=5s
KillMode=mixed
TimeoutStopSec=3h

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload && sudo systemctl enable --now gitea-runner`,
		release.BinarySHA["amd64"], release.BinarySHA["arm64"], fmt.Sprintf(release.BinaryURL, "$ARCH"),
		runnerConfig, instance, token)
	return &runnerAddCommands{Docker: docker, Systemd: systemd}
}

// RunnerAdd renders the guided setup of a new runner, with the commands for the one-time token given by the token query
func RunnerAdd(ctx *context.Context) {
	ctx.Data["PageIsSharedSettingsRunners"] = true
	ctx.Data["Title"] = ctx.Tr("actions.runners.add.title")
	ctx.Data["PageType"] = "runner-add"
	rCtx, err := getRunnersCtx(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	ctx.Data["RunnersLink"] = rCtx.RedirectLink
	ctx.Data["RunnerVersion"] = actions_module.RunnerRelease.Version
	ctx.Data["RunnerJobLimits"] = runnerJobLimits
	if group := runnerAddGroup(ctx, rCtx); ctx.Written() {
		return
	} else if group != nil {
		ctx.Data["RunnerAddGroup"] = group
	}
	if ctx.FormString("token") != "" {
		token := findOneTimeRunnerToken(ctx, rCtx)
		if ctx.Written() {
			return
		}
		if token.GroupID != 0 {
			group, _, err := db.GetByID[actions_model.ActionRunnerGroup](ctx, token.GroupID)
			if err != nil {
				ctx.ServerErrorAuto(err)
				return
			}
			ctx.Data["RunnerAddGroup"] = group
		}
		ctx.Data["RunnerAddToken"] = token
		ctx.Data["RunnerAddCommands"] = newRunnerAddCommands(token.Token)
		if !renderRunnerAddStatus(ctx, rCtx, token) {
			return
		}
	}
	ctx.HTML(http.StatusOK, rCtx.Template)
}

// RunnerAddPost creates a one-time registration token
func RunnerAddPost(ctx *context.Context) {
	rCtx, err := getRunnersCtx(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	group := runnerAddGroup(ctx, rCtx)
	if ctx.Written() {
		return
	}
	var token *actions_model.ActionRunnerToken
	if group != nil {
		token, err = actions_model.NewOneTimeRunnerGroupToken(ctx, group)
	} else {
		token, err = actions_model.NewOneTimeRunnerToken(ctx, rCtx.OwnerID, rCtx.RepoID)
	}
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	audit.RecordScopedByID(ctx, rCtx.OwnerID, rCtx.RepoID, audit.RunnerToken, "one_time", true, "runner_group_id", token.GroupID)
	ctx.Redirect(rCtx.RedirectLink + "new?token=" + strconv.FormatInt(token.ID, 10))
}

// RunnerAddStatus renders the live state of the runner registering with a one-time token
func RunnerAddStatus(ctx *context.Context) {
	rCtx, err := getRunnersCtx(ctx)
	if err != nil {
		ctx.ServerErrorAuto(err)
		return
	}
	token := findOneTimeRunnerToken(ctx, rCtx)
	if ctx.Written() {
		return
	}
	if renderRunnerAddStatus(ctx, rCtx, token) {
		ctx.HTML(http.StatusOK, "shared/actions/runner_add_status")
	}
}

// runnerAddGroup returns the group the new runner joins, nil if none was asked for
func runnerAddGroup(ctx *context.Context, rCtx *runnersCtx) *actions_model.ActionRunnerGroup {
	if ctx.FormString("group") == "" {
		return nil
	}
	group, _, err := db.GetByID[actions_model.ActionRunnerGroup](ctx, ctx.FormInt64("group"))
	if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	if group == nil || rCtx.RepoID != 0 || group.OwnerID != rCtx.OwnerID { // repositories have no groups of their own
		ctx.NotFound()
		return nil
	}
	return group
}

func findOneTimeRunnerToken(ctx *context.Context, rCtx *runnersCtx) *actions_model.ActionRunnerToken {
	token, err := actions_model.GetOneTimeRunnerToken(ctx, ctx.FormInt64("token"), rCtx.OwnerID, rCtx.RepoID)
	if errors.Is(err, util.ErrNotExist) && rCtx.RepoID == 0 {
		token, err = actions_model.GetOneTimeRunnerGroupToken(ctx, ctx.FormInt64("token"), rCtx.OwnerID)
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound()
		return nil
	} else if err != nil {
		ctx.ServerErrorAuto(err)
		return nil
	}
	return token
}

// renderRunnerAddStatus fills the data of runner_add_status, the state is one of waiting, expired, registered, online and deleted
func renderRunnerAddStatus(ctx *context.Context, rCtx *runnersCtx, token *actions_model.ActionRunnerToken) bool {
	state := "waiting"
	switch {
	case token.RunnerID != 0:
		runner, exist, err := db.GetByID[actions_model.ActionRunner](ctx, token.RunnerID)
		if err != nil {
			ctx.ServerErrorAuto(err)
			return false
		}
		switch {
		case !exist:
			state = "deleted"
		case runner.IsOnline():
			state = "online"
		default:
			state = "registered"
		}
		if exist {
			ctx.Data["RunnerAddRunner"] = runner
			ctx.Data["RunnerAddRunnerLink"] = rCtx.RedirectLink + strconv.FormatInt(runner.ID, 10)
		}
	case time.Now().Unix() >= int64(token.ExpiresUnix):
		state = "expired"
	}
	ctx.Data["RunnerAddState"] = state
	ctx.Data["RunnerAddExpires"] = token.ExpiresUnix
	ctx.Data["RunnerAddStatusLink"] = rCtx.RedirectLink + "new/status?token=" + strconv.FormatInt(token.ID, 10)
	ctx.Data["RunnerAddRefresh"] = state != "online" && state != "expired" && state != "deleted"
	return true
}
