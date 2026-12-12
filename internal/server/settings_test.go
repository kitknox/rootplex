package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalScriptHelpers(t *testing.T) {
	s := newServer(Config{})
	s.initCatalog()
	x, err := s.compile("init.lua", []any{M{"source": `
 rootplex.mode("editing", {exclusive=true})
 rootplex.bind("editing/ctrl+b>r", "rename", {label="ok"})
 local b=rootplex.bindings()
 assert(b[1].key=="ctrl+b>r" and b[1].mode=="editing" and b[1].args.label=="ok")
 b[1].args.label="changed"
 assert(rootplex.bindings()[1].args.label=="ok")
 assert(rootplex.modes()[1].name=="editing" and rootplex.modes()[1].exclusive)
 local result=assert(rootplex.exec({"/bin/cat"},{stdin="hello"}))
 assert(result.ok and result.code==0 and result.stdout=="hello" and result.stderr=="")
 local failed=assert(rootplex.exec({"/usr/bin/false"}))
 assert(not failed.ok and failed.code==1)
 `}})
	if err != nil {
		t.Fatal(err)
	}
	defer x.close()
	client, err := s.compile("client", []any{M{"name": "init.lua", "source": `
 assert(rootplex.exec==nil)
 assert(not pcall(rootplex.set,"resume.trust.app",{command={"/bin/cat"},dir="/tmp"}))
 `}})
	if err != nil {
		t.Fatal(err)
	}
	client.close()
}

func TestLocalResumeDeclarations(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.lua")
	const source = `
 rootplex.set("resume.trust.viewer",{command={"/bin/cat",rootplex.match.uuid},dir={"/tmp","/var/**"}})
 rootplex.set("resume.trust.disabled",{command={"/bin/cat"},dir="/tmp"})
 rootplex.set("resume.trust.disabled",false)
 rootplex.set("resume.trust.invalid",{command={"/bin/cat"},dir="/tmp"})
 rootplex.set("resume.trust.invalid",{command={"/bin/cat"},dir="/tmp",unknown=true})
 rootplex.set("resume.trust.unrestricted",{command={"/bin/cat"}})
 rootplex.trust{name="missing",path="/bin/cat",cwd="/does-not-exist/rootplex-test"}
 `
	if err := os.WriteFile(config, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := CheckConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	rules := r["trust"].([]M)
	if len(rules) != 3 || rules[0]["exact_dir"] != true || rules[1]["exact_dir"] != false || rules[0]["name"] != "viewer" || rules[2]["name"] != "missing" {
		t.Fatalf("unexpected trust rules %+v", rules)
	}
	if len(r["diagnostics"].([]M)) != 3 {
		t.Fatalf("missing diagnostics %+v", r)
	}
}

func TestDiscoveryScope(t *testing.T) {
	s := newServer(Config{})
	s.initCatalog()
	h, err := s.call(&client{}, "help.all", M{})
	if err != nil || h["http"] != nil {
		t.Fatal("unexpected help envelope", err)
	}
	h = s.discovery(true, true)
	if h["http"] == nil || len(arr(h["methods"])) != 35 {
		t.Fatal("unexpected session method catalog")
	}
	keys := map[string]bool{}
	for _, raw := range arr(h["methods"]) {
		keys[str(obj(raw), "name")] = true
	}
	if !keys["block.method"] || !keys["block_creator.list"] || keys["session.create"] || keys["session.transfer_window"] {
		t.Fatal("wrong set of session operations")
	}
}

func TestOneShotClientScript(t *testing.T) {
	const script = `rootplex.action{name="cli_script",run=function(ctx,args)
  assert(rootplex.exec==nil and ctx.client_id=="test")
  local result=assert(rootplex.session.set_label{label=args.label})
  return result.revision
 end}`
	calls := 0
	result, err := RunClientScript("test", script, M{"action": "cli_script", "session_id": "work", "args": M{"label": "ready"}}, func(method string, params M) (M, error) {
		calls++
		if method != "session.set_label" || params["session_id"] != "work" || params["label"] != "ready" {
			t.Fatalf("unexpected call %s %v", method, params)
		}
		return M{"revision": 12}, nil
	})
	if err != nil || calls != 1 || result["result"] != float64(12) {
		t.Fatalf("calls=%d result=%v err=%v", calls, result, err)
	}
}
