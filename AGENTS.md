# Instructions for coding agents

## Git
- Never commit. Leave changes uncommitted so I can review the diff first. Commit only when I say "commit".
- Never push. Push only when I say "push".
- Never rewrite history (`reset`, `rebase`, `commit --amend`, force push) without asking.

## Code
- Go standard library only. No third-party packages in the server (`e2e/` may use SDKs).
- The storage engine stays our own. Don't import an S3-compatible system.
- Out of scope: SigV4 verification, auth, ACLs, versioning, multiple nodes.
- Few comments: one line per Go type and per non-obvious function. Keep the README short.

## Before saying a change is done
1. `go vet ./...`
2. `go test -race -count=1 ./...`
3. `./e2e/run.sh` when the change touches HTTP behavior or the storage format.

Report failures with their output. Don't call a change done if a check failed.

## Answers
- Short and direct. Lead with the answer.
- End with one concrete next step.
