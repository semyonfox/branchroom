// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package fsinfo

import (
	"golang.org/x/sys/unix"
)

// file locks and shared memory cannot be trusted on these between hosts, FUSE is left out because it can be local
var networkFilesystems = map[uint32]string{
	unix.NFS_SUPER_MAGIC:  "NFS",
	unix.SMB_SUPER_MAGIC:  "SMB",
	unix.CIFS_SUPER_MAGIC: "SMB",
	unix.SMB2_SUPER_MAGIC: "SMB",
	unix.V9FS_MAGIC:       "9P",
	unix.CEPH_SUPER_MAGIC: "CephFS",
	unix.AFS_SUPER_MAGIC:  "AFS",
}

func statfs(path string) (*Info, error) {
	var buf unix.Statfs_t
	if err := unix.Statfs(path, &buf); err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return nil, err
	}
	blockSize := uint64(buf.Bsize)
	return &Info{
		Free:     buf.Bavail * blockSize,
		Total:    buf.Blocks * blockSize,
		ReadOnly: buf.Flags&unix.ST_RDONLY != 0,
		Device:   uint64(stat.Dev), //nolint:unconvert // the type differs between architectures
		Network:  networkFilesystems[uint32(buf.Type)],
	}, nil
}
