// Package consoleprobe defines the fixed, non-secret guest probe report format.
package consoleprobe

import "regexp"

const Prefix = "INFESTATION-PEER-PROBE/1"

var runID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func ValidRunID(id string) bool { return runID.MatchString(id) }
