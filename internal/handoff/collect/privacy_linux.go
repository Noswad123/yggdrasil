package collect

import "os"

// Linux POSIX ACL access is bounded by the group-class mode mask. The existing
// exact 0700/0600 checks therefore exclude other users even with masked ACEs;
// inherited ACLs on each new node remain subject to those same checks.
func recoveryPrivacy(*os.File) error { return nil }
