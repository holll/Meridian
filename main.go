package main

import "meridian/internal/master"

// Set by the release build with -ldflags "-X main.appVersion=vX.Y.Z".
var appVersion = "dev"

func main() { master.Run(appVersion) }
