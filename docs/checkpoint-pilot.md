# Local checkpoint pilot

Try a migration you would otherwise do with a coding agent. Use a disposable
copy of a trusted local project, synthetic data and an independent backup.
Check that the copy has no production credentials, shared storage, remote
database URLs or background jobs that can affect real services.

[Install slopack](../README.md#install) and run `slopack version`. Local
checkpoints require 0.1.0-alpha.5 or later. Run the following steps from
the running Compose project's directory.

1. Pick one useful check, such as reading a user via the API and comparing
   the hash of their avatar. Save the expected result outside the project.
2. Run `slopack inspect`. Check that it sees the database and uploads.
   Stop if anything important is missing or another writer cannot be paused.
3. Run `slopack checkpoint "before migration" --consistency quiesced`.
   This temporarily stops Compose writers. Record the ID and inspect
   `slopack show ID`. Do not proceed on a partial or failed capture.
4. Try the migration on the disposable copy. Leave its result in place.
   Run `slopack history` and `slopack restore ID --to ../recovered --start --dry-run`
   with the recorded ID and a fresh directory. Review the plan before
   running the same command without `--dry-run` and confirming it.
5. Run the original check **against the recovered copy**. Confirm the
   migration result in the original project is unchanged. If Compose names
   or ports collide, record the blocker; don't remove the original resources.

Record the time to the first working request, manual steps, any missing
state and how this compares with your usual method. Do not send archives,
keys, logs or project data. After 7–14 days, note whether another suitable
task arose and whether you used a checkpoint without a reminder. A week
without a suitable task is different from choosing not to use the tool.
