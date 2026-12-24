// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package privatearea

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	branchroom_model "gitea.dev/models/branchroom"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/util"
)

type pushCommand struct{ oldID, newID, ref string }

// PushRequest is what a client sends to receive-pack before the pack.
type PushRequest struct {
	Raw      []byte // the commands as sent, without shallow lines
	commands []pushCommand
	sideband bool
	report   bool
}

const maxPushRequestSize = 16 * 1024 * 1024

func readPktLine(r io.Reader) (line []byte, flush bool, err error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, false, err
	}
	n, err := strconv.ParseUint(string(size[:]), 16, 16)
	if err != nil {
		return nil, false, fmt.Errorf("readPktLine: %w", err)
	}
	if n == 0 {
		return nil, true, nil
	} else if n < 4 {
		return nil, false, errors.New("readPktLine: invalid length")
	}
	line = make([]byte, n-4)
	_, err = io.ReadFull(r, line)
	return line, false, err
}

func pktLine(data string) string { return fmt.Sprintf("%04x%s", len(data)+4, data) }

// ReadPushRequest leaves r at the start of the pack.
func ReadPushRequest(r io.Reader) (*PushRequest, error) {
	req := &PushRequest{}
	var raw bytes.Buffer
	hasOptions := false
	for {
		line, flush, err := readPktLine(r)
		if err != nil {
			return nil, err
		}
		if flush {
			raw.WriteString("0000")
			break
		}
		if raw.Len() > maxPushRequestSize {
			return nil, util.NewInvalidArgumentErrorf("too many refs in one push")
		}
		text, capabilities, isFirst := strings.Cut(string(line), "\x00")
		if strings.HasPrefix(text, "shallow ") {
			continue // the view has the whole history
		}
		fields := strings.SplitN(strings.TrimSuffix(text, "\n"), " ", 3)
		if len(fields) != 3 || !branchroom_model.IsGitObjectID(fields[0]) || !branchroom_model.IsGitObjectID(fields[1]) {
			return nil, util.NewInvalidArgumentErrorf("unexpected push command")
		}
		if isFirst {
			caps := strings.Fields(capabilities)
			req.sideband = slices.Contains(caps, "side-band-64k")
			req.report = slices.Contains(caps, "report-status") || slices.Contains(caps, "report-status-v2")
			hasOptions = slices.Contains(caps, "push-options")
		}
		req.commands = append(req.commands, pushCommand{oldID: fields[0], newID: fields[1], ref: fields[2]})
		raw.WriteString(pktLine(string(line)))
	}
	for hasOptions && len(req.commands) > 0 {
		line, flush, err := readPktLine(r)
		if err != nil {
			return nil, err
		}
		if flush {
			raw.WriteString("0000")
			break
		}
		if raw.Len() > maxPushRequestSize {
			return nil, util.NewInvalidArgumentErrorf("too many push options")
		}
		raw.WriteString(pktLine(string(line)))
	}
	req.Raw = raw.Bytes()
	return req, nil
}

func (req *PushRequest) newIDs() []string {
	ids := make([]string, 0, len(req.commands))
	for _, command := range req.commands {
		if !git.IsEmptyObjectID(command.newID) {
			ids = append(ids, command.newID)
		}
	}
	return ids
}

// IsEmpty finds the request Git sends first to see whether it is signed in, and a push with nothing to do.
func (req *PushRequest) IsEmpty() bool { return len(req.commands) == 0 }

// HasPack is false for a push that only deletes.
func (req *PushRequest) HasPack() bool { return len(req.newIDs()) > 0 }

// ReceivePack stores the pack that follows the request in the view, where no other request can see it.
func (req *PushRequest) ReceivePack(ctx context.Context, viewPath string, r io.Reader) error {
	if !req.HasPack() {
		return nil
	}
	if err := gitcmd.NewCommand("index-pack", "--stdin", "--fix-thin").WithDir(viewPath).WithStdinCopy(r).RunWithStderr(ctx); err != nil {
		return fmt.Errorf("ReceivePack: %w", err)
	}
	return nil
}

func (req *PushRequest) refuse(w io.Writer, reason string) error {
	if !req.report {
		return nil
	}
	var report strings.Builder
	report.WriteString(pktLine("unpack ok\n"))
	for _, command := range req.commands {
		report.WriteString(pktLine("ng " + command.ref + " " + reason + "\n"))
	}
	report.WriteString("0000")
	out := report.String()
	if req.sideband {
		var wrapped strings.Builder
		for chunk := range slices.Chunk([]byte(out), 60*1024) {
			wrapped.WriteString(pktLine("\x01" + string(chunk)))
		}
		out = wrapped.String() + "0000"
	}
	_, err := io.WriteString(w, out)
	return err
}

// resolvePush picks the store a push belongs to: nil for the public repository.
func (view *GitView) resolvePush(ctx context.Context, req *PushRequest) (*View, error) {
	var target *View
	public := 0
	for _, command := range req.commands {
		if !strings.HasPrefix(command.ref, privateRefPrefix) {
			public++
			continue
		}
		area, err := ResolveRef(ctx, view.Areas, command.ref)
		if err != nil {
			return nil, err
		}
		if target != nil && target.ID != area.ID {
			return nil, util.NewInvalidArgumentErrorf("these branches belong to different private areas, push them separately. Nothing was changed")
		}
		target = area
	}
	if target != nil && public > 0 {
		return nil, util.NewInvalidArgumentErrorf("push private and public branches separately. Nothing was changed")
	}
	return target, nil
}

// ResolveRef picks the area a private branch belongs to, or explains why doer can't push it.
func ResolveRef(ctx context.Context, areas []*View, ref string) (*View, error) {
	var target *View
	for _, area := range areas {
		refs, err := listRefs(ctx, area.Hidden, ref)
		if err != nil {
			return nil, err
		}
		if _, exists := refs[ref]; exists {
			if target != nil {
				return nil, util.NewInvalidArgumentErrorf("two private areas have a branch with this name, rename one of them first")
			}
			target = area
		}
	}
	if target == nil {
		for _, area := range areas {
			if strings.HasPrefix(ref, privateRefPrefix+area.Name+"/") {
				target = area
				break
			}
		}
	}
	if target == nil && len(areas) == 1 {
		target = areas[0]
	}
	if target == nil {
		names := make([]string, 0, len(areas))
		for _, area := range areas {
			names = append(names, "private/"+area.Name+"/")
		}
		return nil, util.NewInvalidArgumentErrorf("say which private area this is for by starting the branch name with one of: %s", strings.Join(names, ", "))
	}
	if !target.CanWrite() {
		return nil, util.NewInvalidArgumentErrorf("you can read the private area %s but not push to it", target.Name)
	}
	return target, nil
}

// Push hands a received push on to the public or a hidden repository, where the usual hooks run and decide.
// The pack is made again because the client left out what it saw in any store, not only the one it pushes to.
func (view *GitView) Push(ctx context.Context, doer *user_model.User, req *PushRequest, w io.Writer) (target *repo_model.Repository, err error) {
	area, err := view.resolvePush(ctx, req)
	if errors.Is(err, util.ErrInvalidArgument) {
		return nil, req.refuse(w, err.Error())
	} else if err != nil {
		return nil, err
	}
	target = view.Parent
	if area != nil {
		target = area.Hidden
		if err := SyncPublic(ctx, view.Parent, area.Area); err != nil {
			return nil, err
		}
	}

	input := io.Reader(bytes.NewReader(req.Raw))
	if newIDs := req.newIDs(); len(newIDs) > 0 {
		has, err := listRefs(ctx, target, "refs/")
		if err != nil {
			return nil, err
		}
		revs := strings.Builder{}
		revs.WriteString(strings.Join(newIDs, "\n") + "\n")
		for _, oid := range has {
			revs.WriteString("^" + oid + "\n")
		}
		pack, err := os.CreateTemp(view.Path, "push-pack")
		if err != nil {
			return nil, err
		}
		defer pack.Close()
		if err := gitcmd.NewCommand("pack-objects", "--revs", "--stdout", "--delta-base-offset", "-q").WithDir(view.Path).
			WithStdinBytes([]byte(revs.String())).WithStdoutCopy(pack).RunWithStderr(ctx); err != nil {
			if strings.Contains(err.Stderr(), "bad object") || strings.Contains(err.Stderr(), "missing") {
				return nil, req.refuse(w, "some history is missing, run git fetch --unshallow and push again")
			}
			return nil, fmt.Errorf("Push: %w", err)
		}
		if _, err := pack.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		input = io.MultiReader(input, bufio.NewReader(pack))
	}

	env := append(os.Environ(), repo_module.DoerPushingEnvironment(doer, target, false)...)
	env = append(env, "SSH_ORIGINAL_COMMAND=receive-pack") // makes the pre-receive and post-receive hooks run
	if err := gitcmd.NewCommand("receive-pack", "--stateless-rpc", ".").WithRepo(target).WithEnv(env).WithStdinCopy(input).WithStdoutCopy(w).RunWithStderr(ctx); err != nil {
		return target, fmt.Errorf("Push: %w", err)
	}
	return target, nil
}
