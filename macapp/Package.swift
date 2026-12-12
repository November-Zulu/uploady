// swift-tools-version:5.9

// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

import PackageDescription

// The uploady Mac app: a menu bar front end for the uploady service.
//
//   UploadyKit        models, API client, service management and views
//   UploadyApp        the app itself (assembled into Uploady.app by build.sh)
//   UploadySnapshots  renders the views with sample data into image files,
//                    for checking the interface without running the app
//   UploadyBrand      exports the brand assets (app icon, menu bar icons,
//                    logo lockups) from the drawing code in UploadyKit
let package = Package(
    name: "UploadyMac",
    platforms: [.macOS(.v14)],
    targets: [
        .target(name: "UploadyKit"),
        .executableTarget(name: "UploadyApp", dependencies: ["UploadyKit"]),
        .executableTarget(name: "UploadySnapshots", dependencies: ["UploadyKit"]),
        .executableTarget(name: "UploadyBrand", dependencies: ["UploadyKit"]),
        .testTarget(name: "UploadyKitTests", dependencies: ["UploadyKit"]),
    ]
)
