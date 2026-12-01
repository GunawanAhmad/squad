package runner

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNowBlock(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Makassar")
	if err != nil {
		t.Fatal(err)
	}
	// 17:05 UTC is 01:05 the next day in Makassar (UTC+8).
	now := time.Date(2026, 11, 30, 17, 5, 0, 0, time.UTC)
	got := NowBlock(now, loc)
	for _, want := range []string{"Tuesday", "1 December 2026", "01:05", "Asia/Makassar", "UTC+8:00"} {
		if !strings.Contains(got, want) {
			t.Errorf("NowBlock missing %q:\n%s", want, got)
		}
	}
}

func TestTimeZone(t *testing.T) {
	t.Setenv("TZ", "Europe/Berlin")
	if got := TimeZone().String(); got != "Europe/Berlin" {
		t.Errorf("TimeZone() = %q, want Europe/Berlin", got)
	}

	t.Setenv("TZ", "Not/AZone")
	if got := TimeZone(); got != time.UTC {
		t.Errorf("invalid TZ should fall back to UTC, got %q", got)
	}
}

// mapSettings is a SettingsStore over a literal map.
type mapSettings map[string]string

func (m mapSettings) Settings(context.Context) (map[string]string, error) { return m, nil }

func TestDefaultModel(t *testing.T) {
	avail := []string{"claude/opus", "openrouter/x", "opencode-go/deepseek-v4.1-flash"}
	cases := []struct {
		name    string
		avail   []string
		setting string
		want    string
	}{
		{"the setting when it is available", avail, "openrouter/x", "openrouter/x"},
		{"the first model when the setting is gone", avail, "gone/y", "claude/opus"},
		{"an empty catalog normalizes the setting", nil, "deepseek-v4.1-flash", "opencode-go/deepseek-v4.1-flash"},
		{"nothing set and nothing detected", nil, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultModel(tc.avail, tc.setting); got != tc.want {
				t.Fatalf("DefaultModel(%v, %q) = %q, want %q", tc.avail, tc.setting, got, tc.want)
			}
		})
	}
}

func TestLoadSettingsDefaultModel(t *testing.T) {
	set := LoadSettings(context.Background(), mapSettings{
		SettingDefaultModel:   "deepseek-v4.1-flash",
		SettingJobsModel:      "qwen3.8-max",
		SettingDisabledAgents: " claude, ,opencode",
	})
	if !set.AgentOff("claude") || !set.AgentOff("opencode") || len(set.DisabledAgents) != 2 {
		t.Fatalf("disabled agents = %q", set.DisabledAgents)
	}
	if set.DefaultModel != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("default model = %q", set.DefaultModel)
	}
	if set.JobsModel != "opencode-go/qwen3.8-max" {
		t.Fatalf("jobs model = %q", set.JobsModel)
	}
}
