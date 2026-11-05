package kiro

import "testing"

func TestChatRegion(t *testing.T) {
	cases := map[string]string{
		"":     DefaultRegion,
		"junk": DefaultRegion,
		"arn:aws:codewhisperer:eu-central-1:123456789012:profile/ABC": "eu-central-1",
		"arn:aws:codewhisperer:us-east-1:123456789012:profile/ABC":    "us-east-1",
	}
	for arn, want := range cases {
		if got := ChatRegion(arn); got != want {
			t.Fatalf("ChatRegion(%q) = %q, want %q", arn, got, want)
		}
	}
}

func TestParseImportJSON(t *testing.T) {
	accounts, err := ParseImportJSON([]byte(`{"email":"a@example.com","accessToken":"at","refreshToken":"rt","clientId":"cid","clientSecret":"cs","provider":"BuilderId"}`))
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts=%v err=%v", accounts, err)
	}
	meta := accounts[0].Metadata()
	if meta["type"] != "kiro" || meta[KeyRefreshToken] != "rt" || meta[KeyClientID] != "cid" || meta[KeyRegion] != DefaultRegion || meta[KeyAuthMethod] != "BuilderId" {
		t.Fatalf("metadata = %v", meta)
	}
	list, err := ParseImportJSON([]byte(`[{"refreshToken":"a","clientId":"c","clientSecret":"s"},{"refresh_token":"b","client_id":"c","client_secret":"s","region":"eu-west-1"}]`))
	if err != nil || len(list) != 2 || list[1].Region != "eu-west-1" {
		t.Fatalf("list=%v err=%v", list, err)
	}
	if _, err = ParseImportJSON([]byte(`{"refreshToken":"a"}`)); err == nil {
		t.Fatal("expected error for social login without client credentials")
	}
}
