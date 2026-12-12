// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

//go:build allbackends

package remote

import (
	_ "github.com/rclone/rclone/backend/all" // every storage backend of rclone
)

// Backends describes the set of linked storage backends.
const Backends = "all"
