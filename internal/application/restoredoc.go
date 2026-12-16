package application

import (
	"fmt"
	"strings"

	"github.com/getslopack/slopack/internal/manifest"
)

const restoreDoc = "RESTORE.md"

// restoreText is the RESTORE.md of an archive. It is generated from the
// manifest and the ContextPaths the snapshot keeps, and holds no secrets:
// resources are named by ID.
func restoreText(m *manifest.Manifest, contextKept []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Restore %s\n\n", m.Project.Name)
	fmt.Fprintf(&b, "Snapshot %s, created %s by slopack %s on %s/%s.\n\n",
		m.SnapshotID, m.CreatedAt, m.Producer.Version, m.Project.Platform.OS, m.Project.Platform.Architecture)
	switch c := m.Consistency; {
	case c != nil && c.Mode == manifest.ConsistencyQuiesced:
		var stopped []string
		for _, r := range c.Runtimes {
			stopped = append(stopped, r.Stopped...)
		}
		fmt.Fprintf(&b, "The data was captured quiesced, from %s to %s, with these services stopped: %s. "+
			"It is consistent as long as nothing else wrote to it in that interval.\n\n", c.StartedAt, c.EndedAt, strings.Join(stopped, ", "))
		if len(c.UnknownWriters) > 0 {
			fmt.Fprintf(&b, "These may still have written: %s.\n\n", strings.Join(c.UnknownWriters, "; "))
		}
	case c != nil:
		b.WriteString("The data was captured live, with services running: each database dump is consistent on its own, " +
			"but files, volumes, and databases may not match each other.\n\n")
	}
	if len(contextKept) > 0 {
		b.WriteString("## What the project is for\n\nRead these first; they come back with the project, " +
			"and `slopack extract ARCHIVE --target DIR --identity FILE` writes them out without restoring anything else:\n\n")
		for _, p := range contextKept {
			fmt.Fprintf(&b, "- `%s`\n", p)
		}
		b.WriteString("\n")
	}
	b.WriteString("## Resources\n\n")
	for _, r := range m.Resources {
		fmt.Fprintf(&b, "- `%s` (%s)\n", r.ID, r.AdapterID)
	}
	if rp := m.Project.RestorePlatforms; rp != nil {
		fmt.Fprintf(&b, "\n## Platforms\n\nThis archive can be restored only on %s. On other systems restore stops before it writes anything, because:\n\n",
			strings.Join(rp.OS, ", "))
		for _, r := range rp.Reasons {
			fmt.Fprintf(&b, "- %s (`%s`)\n", r.Message, r.Code)
		}
		if rp.Omitted > 0 {
			fmt.Fprintf(&b, "- and %d more\n", rp.Omitted)
		}
	}
	if len(m.ManualActions) > 0 {
		b.WriteString("\n## Not in the archive\n\nThe snapshot could not keep these, so restore them by hand:\n\n")
		for _, a := range m.ManualActions {
			fmt.Fprintf(&b, "- %s", a.Message)
			if a.Code != "" {
				fmt.Fprintf(&b, " (`%s`)", a.Code)
			}
			b.WriteString("\n")
		}
	}
	b.WriteString(`
## Steps

1. Install slopack and Docker with Compose. Restore does not pull or build: the images the project uses must be on the machine, unless the snapshot was taken with --offline. A dry run lists the ones missing.
2. Check the archive with the age identity whose recipient it was written for:

       slopack verify ARCHIVE --identity FILE

3. Restore into a new directory. Its name becomes the Compose project name, so it must not be the name of a project that still exists:

       slopack restore ARCHIVE --target DIR --identity FILE

4. Restore leaves the services stopped. Start the project in DIR as usual, for example with ` + "`docker compose up`" + `.

Secret files, such as ` + "`.env`" + `, are restored with their permissions. Anything outside the archive, such as external services, needs to be restored by hand.
`)
	if m.Project.Platform.OS == "windows" {
		b.WriteString(`
## Permissions

The snapshot was taken on Windows, which keeps no permission bits. Files are restored as 0644, or 0600 if only their owner could access them, and directories as 0755 or 0700. Secret files are always 0600: give a container that runs as another user access to one it mounts. Only files that Git tracked as executable get an executable bit: on Linux or macOS, run ` + "`chmod +x`" + ` on other scripts that need it, such as entrypoints mounted into containers.
`)
	}
	return b.String()
}
