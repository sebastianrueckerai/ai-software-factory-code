# The behaviours of forge that count

The forge part is factoryd's client of Forgejo, with GitHub as the mirror: it merges, lands and
protects branches, mints and revokes the tokens a task carries, reads who may steer a card,
reads checks, commits and job logs, and reads the configuration tree. What the factory relies on:
a merge takes exactly the judged head, a token is scoped and revoked, a retried post is posted
once, protection is what the policy says, and no answer or error carries a credential. Its
production files are `internal/forge/*.go`.
The damage column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake
or no end, 4 a boundary, 5 replay, 6 what a human sees or must decide.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| every call | an answer's status decides its error: 404 is not found, a 4xx a retry cannot mend is a refusal, the rest a failure a retry may mend | 3 | answers_test.go |
| every call | an error never carries the password or token its request carried, and an answer past its read limit is an error | 4 | answers_test.go |
| ChangedBetween | Forgejo 17's 404 FileCommitsCount is no commit, any other 404 a missing repository | 1 | answers_test.go |
| MintToken, RevokeTokenNamed | a task's token holds only its repositories and scope, and a revoke removes every token of the name | 4 | tokens_test.go |
| AdminMintToken, AdminEnsurePackageTeam | an admin mints as the user and a remint revokes the old token; a team wider than asked is not adopted | 4 | admin_test.go |
| AdminRunAccounts, AdminPurgeRunAccount | the list holds every run account and no other user; a purge takes the account with its tokens and its own packages and leaves its organisation, an account gone at the delete is no error, and each check alone protects an account that no run can have left | 4 | admin_test.go |
| RegisterCIRunner | a runner registers ephemeral, and its secret is handed back once | 4 | runners_test.go |
| RepoWriters, Access | only code writers steer a card; a seed project reads only the secrets it names | 4 | writers_test.go |
| EnsureFork | the bot's fork is private with Actions off, made once; any other repository of the name is refused | 4 | forks_test.go |
| MergePullRequest | a merge lands the head it was given with the attribution trailers; a moved head, a closed or conflicting pull request is a refusal; a token merge needs an approval of that head | 1 | merges_test.go |
| LandPullRequest | nothing merges on the vet's reason, on a failed check or while a check is pending; the reads and the merge wait through a Forgejo that is away 5 minutes, with one merge, and a merge whose answer was lost is found | 1 | land_test.go |
| LandPullRequest, ApproveOwn, MergeOwn | the factory's own pull request merges as factory-merge after factory-gate's approval of its head, never without one of the two tokens, and a push during its checks ends the landing with both heads named; a merge that names no head is never sent | 1 and 4: no change of the factory's own merges under main's protection, or a pushed head merges unread | land_test.go |
| CombinedStatus | the status is the worst of the latest per context | 1 | statuses_test.go |
| SaveProjectBranchProtection | the protection saved is the protection read back, and an edit sends absent lists empty | 4 | projectrepos_test.go |
| FindOpenPullRequestForBranch | a stranger's fork with the branch's name is not the factory's pull request | 4 | pulls_test.go |
| CommentTimes | a retried post is posted once, the times-th event's comment exactly once | 5 | comments_test.go |
| ActionRuns, TestedCommit, Holds | a scheduled run is no push run; main's tested commit walks past k8s-only pushes; a head holds a sha only when its history does | 1 | actions_test.go, commits_test.go |
| ActionJobLog | a fix card reads the log of the failed job's own attempt or step | 6 | joblogs_test.go |
| DeleteBranch | the default branch is never deleted | 2 | branches_test.go |
| FileAt, FileContent, CommitFiles | a path is escaped, a directory is no file, and a big commit's answer is read whole | 1 | commits_test.go, contents_test.go |
| PullRequestDiff, Issues | a diff is cut at its bound with a note; a list is read to its empty page | 6 | diffs_test.go, issues_test.go |
| mirror store | a mirror's token is sealed at rest and opens only for its project | 4 | mirrorstore_test.go |
| branch sweep | the branch of a card that has not ended is kept | 2 | branchsweep_test.go |
