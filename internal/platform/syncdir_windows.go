package platform

// SyncDir makes the creation, rename, or removal of entries in dir durable.
// Windows cannot open a directory for flushing, and NTFS journals these
// changes itself, so there is nothing to do.
func SyncDir(string) error { return nil }
