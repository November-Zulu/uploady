// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"context"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
)

// CheckBwLimit reports whether s is a valid bandwidth limit in rclone's
// --bwlimit syntax.
func CheckBwLimit(s string) error {
	var timetable fs.BwTimetable
	return timetable.Set(s)
}

// SetBwLimit changes the bandwidth limit of the running service. An empty
// string removes the limit. A single limit applies at once and live is
// true; a timetable is only recorded, because the schedule that switches
// between its entries is set up when the service starts.
func SetBwLimit(s string) (live bool, err error) {
	var timetable fs.BwTimetable
	if s != "" {
		if err := timetable.Set(s); err != nil {
			return false, err
		}
	}
	fs.GetConfig(context.Background()).BwLimit = timetable
	if len(timetable) > 1 {
		return false, nil
	}
	accounting.TokenBucket.SetBwLimit(timetable.LimitAt(time.Now()).Bandwidth)
	return true, nil
}
