//go:build !unix

package caddygo

import "os"

const trafficLogOpenFlags = os.O_RDONLY
