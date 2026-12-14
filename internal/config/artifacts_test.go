package config

import (
	"encoding/json"
	goparser "go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDeploymentArtifacts(t *testing.T) {
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != root && d.Name() != ".github" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml") && !strings.HasSuffix(path, ".json") {
			return nil
		}
		raw, err := os.ReadFile(path) //nolint:gosec // paths come from walking the fixed repository root
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".json") {
			if !json.Valid(raw) {
				t.Errorf("invalid JSON: %s", path)
			}
		} else {
			var value any
			if err := yaml.Unmarshal(raw, &value); err != nil {
				t.Errorf("invalid YAML %s: %v", path, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(root + "/deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var compose struct {
		Services map[string]struct {
			Environment map[string]string `yaml:"environment"`
			DependsOn   map[string]struct {
				Condition string `yaml:"condition"`
			} `yaml:"depends_on"`
			Healthcheck struct {
				Test []string `yaml:"test"`
			} `yaml:"healthcheck"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(raw, &compose); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	_, _ = Load(func(key string) (string, bool) { names[key] = true; return "", false }) // discover exactly the keys Load reads
	for _, service := range []string{"migrate", "relay", "worker"} {
		cfg := compose.Services[service]
		for key := range cfg.Environment {
			if !names[key] {
				t.Errorf("%s has unknown env %s", service, key)
			}
		}
		defaults := make(map[string]string, len(cfg.Environment))
		for key, value := range cfg.Environment {
			if strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}") {
				_, fallback, ok := strings.Cut(value[2:len(value)-1], ":-")
				if !ok {
					t.Fatalf("%s has no compose default", key)
				}
				value = fallback
			}
			defaults[key] = value
		}
		c, err := Load(env(defaults))
		if err != nil {
			t.Errorf("%s config: %v", service, err)
		}
		if err := c.ValidateServe(); err != nil {
			t.Errorf("%s serve config: %v", service, err)
		}
	}
	if compose.Services["migrate"].DependsOn["postgres"].Condition != "service_healthy" {
		t.Error("migrate must wait for healthy Postgres")
	}
	for _, service := range []string{"relay", "worker"} {
		cfg := compose.Services[service]
		if cfg.DependsOn["migrate"].Condition != "service_completed_successfully" {
			t.Errorf("%s must wait for migrations", service)
		}
		if strings.Join(cfg.Healthcheck.Test, " ") != "CMD /relay healthcheck" {
			t.Errorf("%s lacks binary health check", service)
		}
	}
	raw, err = os.ReadFile(root + "/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var entry struct {
		Include []string `yaml:"include"`
	}
	if err := yaml.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	if len(entry.Include) != 1 || entry.Include[0] != "deploy/compose.yaml" {
		t.Fatalf("compose include: %v", entry.Include)
	}
}

// Production packages have a deliberately small import graph. The demo receiver
// uses webhook verification; testutil is test-only and owns integration fixtures.
func TestPackageBoundaries(t *testing.T) {
	const prefix = "github.com/atomicman57/hookrelay/internal/"
	allowed := map[string]map[string]bool{
		"engine": {"store": true}, "httpapi": {"store": true}, "webhook": {"engine": true},
		"store": {}, "config": {}, "telemetry": {}, "demo": {"store": true, "webhook": true},
	}
	for pkg, deps := range allowed {
		files, err := filepath.Glob("../" + pkg + "/*.go")
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			source, err := goparser.ParseFile(token.NewFileSet(), file, nil, goparser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range source.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				if target, ok := strings.CutPrefix(path, prefix); ok {
					target = strings.Split(target, "/")[0]
					if target != pkg && !deps[target] {
						t.Errorf("%s imports forbidden %s", file, path)
					}
				}
			}
		}
	}
}

func TestCIUsesBoundedReadOnlyJobs(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Permissions map[string]string `yaml:"permissions"`
		Concurrency struct {
			Cancel bool `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Timeout int `yaml:"timeout-minutes"`
			Steps   []struct {
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	if workflow.Permissions["contents"] != "read" || !workflow.Concurrency.Cancel || workflow.Env["GOFLAGS"] != "-mod=readonly" {
		t.Fatal("CI must restrict permissions, cancel superseded work, and lock modules")
	}
	raw, err = os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]bool{}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if target, _, ok := strings.Cut(line, ":"); ok && !strings.ContainsAny(target, " \t=") {
			targets[target] = true
		}
	}
	for name, job := range workflow.Jobs {
		if job.Timeout <= 0 {
			t.Errorf("%s has no timeout", name)
		}
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/setup-go@") && step.With["go-version-file"] != "go.mod" {
				t.Errorf("%s must use go.mod", name)
			}
			words := strings.Fields(step.Run)
			for i, word := range words {
				if word == "make" && i+1 < len(words) && !targets[words[i+1]] {
					t.Errorf("%s references missing target %s", name, words[i+1])
				}
			}
		}
	}
}
