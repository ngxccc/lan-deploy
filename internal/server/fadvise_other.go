//go:build !linux

package server

import "os"

func adviseSequential(_ *os.File) {}

func adviseDontNeed(_ *os.File, _, _ int64) {}
