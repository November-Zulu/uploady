// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build !allbackends

package remote

// The storage backends that are linked in. The default build carries only
// what uploady is used with: local directories (which includes mounted
// shares) and SMB servers. Linking a backend is what makes rclone remotes
// of its type usable as destinations.
//
// Build with "-tags allbackends" (make build-all) to link every backend
// rclone has; to add a single one, import it here.
import (
	_ "github.com/rclone/rclone/backend/local" // local directories
	_ "github.com/rclone/rclone/backend/smb"   // SMB / CIFS servers
)

// Backends describes the set of linked storage backends.
const Backends = "local, smb"
