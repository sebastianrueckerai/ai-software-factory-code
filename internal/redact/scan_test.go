package redact_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

const plantedDiff = "diff --git a/internal/x/x_test.go b/internal/x/x_test.go\n" +
	"index 1111111..2222222 100644\n" +
	"--- a/internal/x/x_test.go\n" +
	"+++ b/internal/x/x_test.go\n" +
	"@@ -10,4 +10,7 @@ func TestX(t *testing.T) {\n" +
	" \ta := 1\n" +
	"-\tpassword = \"oldpassword1\"\n" +
	"+\tb := 3\n" +
	"+\tpassword = \"hunter2hunter2\"\n" +
	" \tc := 4\n" +
	"+const key = `-----BEGIN RSA PRIVATE KEY-----\n" +
	"+MIIEowIBAAKCAQEA\n" +
	"+-----END RSA PRIVATE KEY-----`\n" +
	" \td := `sk-context0000000000000000000000`\n" +
	"diff --git a/cfg/app.env b/cfg/app.env\n" +
	"new file mode 100644\n" +
	"--- /dev/null\n" +
	"+++ b/cfg/app.env\n" +
	"@@ -0,0 +1,10 @@\n" +
	"+DATABASE_URL=postgres://app:s3cretpass@db:5432/app\n" +
	"+AWS_KEY=AKIAIOSFODNN7EXAMPLE\n" +
	"+GH=ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789\n" +
	"+GL=glpat-aBcDeFgHiJkLmNoPqRsT\n" +
	"+OPENAI=sk-proj-aBcDeFgHiJkLmNoPqRsTuV\n" +
	"+curl -H 'Authorization: Bearer abcdef0123456789xyz' host\n" +
	"+DB_PASSWORD=envpass0001\n" +
	"+  password: yamlpass0001\n" +
	"+api-key: \"apikeyvalue01\"\n" +
	"+client_secret: \"clientsecret01\"\n" +
	"diff --git a/old.txt b/old.txt\n" +
	"deleted file mode 100644\n" +
	"--- a/old.txt\n" +
	"+++ /dev/null\n" +
	"@@ -1 +0,0 @@\n" +
	"-token = \"ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789\"\n"

// Each added line with a secret's shape is a hit at its file and its line
// in the new file; removed and context lines are not.
func TestScanDiffFindsPlantedSecrets(t *testing.T) {
	want := []redact.Hit{
		{File: "internal/x/x_test.go", Line: 12, Kind: redact.KindAssignment},
		{File: "internal/x/x_test.go", Line: 14, Kind: redact.KindPrivateKey},
		{File: "cfg/app.env", Line: 1, Kind: redact.KindConnection},
		{File: "cfg/app.env", Line: 2, Kind: redact.KindAWS},
		{File: "cfg/app.env", Line: 3, Kind: redact.KindGitHub},
		{File: "cfg/app.env", Line: 4, Kind: redact.KindGitLab},
		{File: "cfg/app.env", Line: 5, Kind: redact.KindAPIKey},
		{File: "cfg/app.env", Line: 6, Kind: redact.KindCredential},
		{File: "cfg/app.env", Line: 7, Kind: redact.KindAssignment},
		{File: "cfg/app.env", Line: 8, Kind: redact.KindAssignment},
		{File: "cfg/app.env", Line: 9, Kind: redact.KindAssignment},
		{File: "cfg/app.env", Line: 10, Kind: redact.KindAssignment},
	}
	if got := redact.ScanDiff(plantedDiff); !slices.Equal(got, want) {
		t.Fatalf("ScanDiff =\n%+v\nwant\n%+v", got, want)
	}
}

func TestScanDiffCleanDiff(t *testing.T) {
	clean := "diff --git a/internal/f/f.go b/internal/f/f.go\n" +
		"--- a/internal/f/f.go\n" +
		"+++ b/internal/f/f.go\n" +
		"@@ -1,2 +1,25 @@\n" +
		" package f\n" +
		"+\treq.Header.Set(\"Authorization\", \"Bearer \"+m.Token)\n" +
		"+\t// missing bearer token\n" +
		"+\tremote := \"ssh://git@forgejo.example/sf/code.git\"\n" +
		"+\thead := \"3f786850e387550fdab836ed7e6dc881de23001b\"\n" +
		"+\tpassword := os.Getenv(\"PASSWORD\")\n" +
		"+\t\tPassword: cfg.Password,\n" +
		"+  password: ${DB_PASSWORD}\n" +
		"+PASSWORD=<changeme>\n" +
		"+  secretName: forgejo-merge-token\n" +
		"+\t\tPassword: cfg.Password\n" +
		"+password_file: /run/secrets/db\n" +
		"+ENV POSTGRES_PASSWORD_FILE=/run/secrets/pg\n" +
		"+existingPasswordSecret: my-db-secret\n" +
		"+password = \"<your-password>\"\n" +
		"+secretName: \"forgejo-merge-token\"\n" +
		"+tokenURL: \"https://example.com/token\"\n" +
		"+token_url = \"https://example.com/token\"\n" +
		"+token: \"${GITHUB_TOKEN_VALUE}\"\n" +
		"+api_key: \"{{.Values.apiKey}}\"\n" +
		"+passwordSecretRef: my-db-secret\n" +
		// public keys are no secrets (roadmap 49): a fixture's or a config's
		"+ssh_public_key: \"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq3Zy0p3a9Jx1mC2b7ZQ0Yt9V2kLw8rS4uN6dEoF1hT op@host\"\n" +
		"+\taccessKey := \"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq3Zy0p3a9Jx1mC2b7ZQ0Yt9V2kLw8rS4uN6dEoF1hT\"\n" +
		"+AGENT_SSH_KEY=ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGq3Zy0p3a9Jx1mC2b7ZQ0Yt9V2kLw8rS4uN6dEoF1hT\n" +
		"+ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBLKAVKRW4L/agxa9/JsRrl160F7DXegqqlw7FOpbS3OaUN7NvcGf3uECkHhOsRUuYJ6HdWDJhYfGshrZpZ2z9AU= user@host\n" +
		"+ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC5fkBtEAFLkQDRlophKgvwQwfy4g+HEVyKririR+5/0aCuLQS6BsAYuZGoXs9H3sVEAz8SNeiuTVd4ME0JU52a3ijnws+FtqxjHlVIKbLTF/qXfEp4gaqdhAimNAOksjQXBdKIGmMcO9EjVEyjO7i/uu79rwf5596WQcRuUO0M+5oyaFw06RqR0ZafiFt2uylh5IgodwvioqKjqGhCEY9Ec3FuT+HVRVv5ZTk/K38Ro6nbXzNaHpQpYKRSDs0ZryrFeaknDqPjbYN7nffj72Q/AMHtezFaiKnGW/rhOjyai2uo4K9ZkrZ8Im4kzD9xHBjdkX3e6QVqOBpkiYW56C+L deploy@prod\n" +
		"+-----BEGIN PUBLIC KEY-----\n"
	if got := redact.ScanDiff(clean); len(got) != 0 {
		t.Fatalf("ScanDiff = %+v", got)
	}
}

// DiffSecrets is every secret value ScanDiff sees on an added line, for a
// scrubber: the value alone, not its key or its quotes; a PEM block's
// body lines too.
func TestDiffSecrets(t *testing.T) {
	want := []string{"hunter2hunter2", "MIIEowIBAAKCAQEA", "s3cretpass", "AKIAIOSFODNN7EXAMPLE",
		"ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789", "glpat-aBcDeFgHiJkLmNoPqRsT", "sk-proj-aBcDeFgHiJkLmNoPqRsTuV", "abcdef0123456789xyz",
		"envpass0001", "yamlpass0001", "apikeyvalue01", "clientsecret01"}
	if got := redact.DiffSecrets(plantedDiff); !slices.Equal(got, want) {
		t.Fatalf("DiffSecrets =\n%q\nwant\n%q", got, want)
	}
	if got := redact.New(redact.DiffSecrets(plantedDiff)...).String("it quotes hunter2hunter2 and envpass0001"); got != "it quotes [redacted] and [redacted]" {
		t.Fatalf("scrubbed = %q", got)
	}
}
