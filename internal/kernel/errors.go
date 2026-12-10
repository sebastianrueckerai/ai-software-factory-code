// Package kernel holds the names that two or more parts of the factory share.
package kernel

import "errors"

var ErrNotFound = errors.New("not found") // shared by the kube, S3, Forgejo and store clients
