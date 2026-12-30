# Umbrella issues

Cross-repository tasks can be indexed by one typed umbrella reference
`<registry>:<id>` (GitHub by default: `github:owner/repo#N`, or bare
`owner/repo#N`). Attach it at creation with `--umbrella <ref>`, or later with
`wb worktree set --umbrella <ref>`. WB carries `Wb-Umbrella: <registry>:<id>`
on commits it makes, adds `Part of <link>` to `wb pr create` bodies, posts a
one-line status comment on `wb pr land`, `wb worktree land`, `retire` and
`abort`. Inspect status with `wb umbrella show` and close with
`wb umbrella close <ref> --apply` once every member has merged or been
archived on the remote (WB never closes automatically):

```sh
wb worktree set <task> --umbrella sneat-co/backstage#845
wb umbrella show sneat-co/backstage#845
wb umbrella close sneat-co/backstage#845
wb umbrella close sneat-co/backstage#845 --apply
```
