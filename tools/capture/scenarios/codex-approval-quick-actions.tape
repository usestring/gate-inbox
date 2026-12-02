# A prompted top-level Codex session stops on a three-choice command
# approval. Quick actions leads with an entry that opens it by name, and
# running it verifies the live pane and focuses the dialog, typing nothing.
# Run with --no-seed --transcripts codex-approval to show just that pane.

Ctrl+n
Sleep 1500ms
Type "codex"
Sleep 800ms
Enter
Sleep 8s
Ctrl+q
Sleep 2s
Screenshot {{SHOTS}}/01-board-codex-waiting.png
Sleep 1s
Ctrl+k
Sleep 2s
Screenshot {{SHOTS}}/02-palette-lists-approval.png
Sleep 1s
Type "approval"
Sleep 1500ms
Screenshot {{SHOTS}}/03-filtered-to-approval.png
Sleep 1s
Enter
Sleep 2500ms
Screenshot {{SHOTS}}/04-focused-native-dialog.png
Sleep 2s
