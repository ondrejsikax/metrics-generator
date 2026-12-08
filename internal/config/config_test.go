package config

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yaml := `
listen: ":1111"
tick: 2s
service: from-file
env: from-file
paths: [/x]
knobs:
  request_rate: 10
presets:
  traffic-spike:
    duration: 1m
    params: {factor: 3}
`
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"MG_CONFIG": path, "MG_LISTEN": ":2222", "MG_SERVICE": "from-env"}
	c, err := Load([]string{"--listen", ":3333"}, func(k string) string { return env[k] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":3333" {
		t.Errorf("flag must win: %s", c.Listen)
	}
	if c.Service != "from-env" {
		t.Errorf("env must beat the file: %s", c.Service)
	}
	if c.Env != "from-file" || c.Tick != 2*time.Second {
		t.Errorf("file must beat defaults: %s %s", c.Env, c.Tick)
	}
	if len(c.Paths) != 1 || c.Paths[0] != "/x" {
		t.Errorf("paths must be replaced, not merged: %v", c.Paths)
	}
	if len(c.Methods) != 4 {
		t.Errorf("defaults lost: %v", c.Methods)
	}
	if c.Knobs["request_rate"] != 10 || *c.Presets["traffic-spike"].Duration != time.Minute {
		t.Errorf("knobs or presets not loaded: %+v %+v", c.Knobs, c.Presets)
	}
}

func TestErrors(t *testing.T) {
	none := func(string) string { return "" }
	if _, err := Load([]string{"--tick", "nope"}, none, io.Discard); err == nil {
		t.Error("bad duration accepted")
	}
	if _, err := Load([]string{"--tick", "0s"}, none, io.Discard); err == nil {
		t.Error("zero tick accepted")
	}
	c := Defaults()
	if err := Parse([]byte("unknown_field: 1"), &c); err == nil {
		t.Error("unknown field accepted")
	}
	if err := Parse([]byte("histogram_buckets: [1, 0.5]"), &c); err != nil || c.Validate() == nil {
		t.Error("unsorted buckets accepted")
	}
}

func TestBoolFlag(t *testing.T) {
	c, err := Load([]string{"--go-collector"}, func(string) string { return "" }, io.Discard)
	if err != nil || !c.GoCollector {
		t.Fatalf("got %v %v", c.GoCollector, err)
	}
}
