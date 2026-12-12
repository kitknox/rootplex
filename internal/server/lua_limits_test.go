package server

import (
	"strings"
	"testing"
)

func TestLuaClientOperationLimits(t *testing.T) {
	// Each expansion here exceeds a one-message limit by at most two
	// bytes. None of the repeated pattern atoms matches the subject.
	for _, tc := range []struct{ name, source string }{
		{"registers", "assert(_printregs ~= nil)"},
		{"repeat", `string.rep("x", 1048577)`},
		{"method", `("xx"):rep(524289)`},
		{"metatable", `getmetatable("").rep("xx", 524289)`},
		{"concat", `local x = string.rep("x",524289) table.concat({x,x})`},
		{"format", `local x = string.rep("x",524289) string.format("%s%s",x,x)`},
		{"gsub", `("ab"):gsub(".",string.rep("x",524289))`},
		{"gsub-function", `local x = string.rep("x",524289) string.gsub("ab",".",function() return x end)`},
		{"gsub-table", `local x = string.rep("x",524289) string.gsub("ab",".",{a=x,b=x})`},
		{"find", `string.find("abcdefgh",string.rep("z*",20).."y")`},
		{"match", `("abcdefgh"):match(string.rep("z-",20).."y")`},
		{"gmatch", `string.gmatch("abcdefgh",string.rep("z?",40).."y")`},
		{"gfind", `string.gfind("abcdefgh",string.rep("z*",20).."y")`},
		{"gsub-pattern", `string.gsub("abcdefgh",string.rep("z*",20).."y","!")`},
		{"escaped-class", `("abcdefgh"):find(string.rep("[%]z]*",20).."y")`},
		{"extra-argument", `("abcdefgh"):find(string.rep("z*",20).."y",1,true,1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c, _ := scriptClient(t, `rootplex.action{name="ok",run=function() return "ready" end}`)
			s.mu.Lock()
			defer s.mu.Unlock()
			original := c.script
			_, err := s.setScript(c, M{"scripts": []any{M{"name": "limits.lua", "source": tc.source}}})
			if err == nil {
				t.Fatal("client operation unexpectedly permitted")
			}
			if c.script != original {
				t.Fatal("failed script replaced the previous script")
			}
		})
	}
}

func TestLuaClientOrdinaryOperations(t *testing.T) {
	s, c, _ := scriptClient(t, `
local function check()
  assert(("ab"):rep(3) == "ababab" and string.rep("x",-2) == "")
  assert(table.concat({"alpha","beta","gamma"},":",2,3) == "beta:gamma")
  assert(string.format("%04d %s %.2f %%",7,"ok",1.5) == "0007 ok 1.50 %")
  assert(not string.format("%d",{private="field"}):find("private",1,true))
  assert(("alpha:7"):match("^([%a_-]+):(%d+)$") == "alpha")
  local line = ("x"):rep(512)
  assert(("  " .. line .. " "):match("^%s*(.-)%s*$") == line)
  local key, data = ("hostname = " .. line):match("(%w+)%s*=%s*(.+)")
  assert(key == "hostname" and data == line)
  assert(("book"):match("(%a)%1") == "o")
  assert(("a(b(c)d)"):match("%b()") == "(b(c)d)")
  assert(("xx!"):find("!",-1,true) == 3)
  local literal = ("a*"):rep(30)
  assert(literal:find(literal,1,true) == 1)
  local value, count = ("a b"):gsub("(%w)", "<%1>")
  assert(value == "<a> <b>" and count == 2)
  assert(("ab"):gsub(".",{a="q"}) == "qb")
  assert(("ab"):gsub("(.)","%0%1%%",1) == "aa%b")
  assert(("ab"):gsub("()",function(pos) return pos end) == "1a2b3")
  assert(("ab"):gsub(".",function() return false end) == "ab")
  assert(("ab"):gsub(".",function(x) return x:upper() end) == "AB")
  local words = {}
  for w in ("one two"):gmatch("%w+") do table.insert(words, w) end
  assert(table.concat(words,"-") == "one-two")
  return "ready"
end
check()
rootplex.action{name="ok",run=check}
`)
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.call(c, "client.action", M{"action": "ok"})
	if err != nil || out["result"] != "ready" {
		t.Fatal(out, err)
	}
}

func TestLuaClientActionLimits(t *testing.T) {
	const script = `
rootplex.action{name="check",run=function()
  assert(_printregs == nil)
  assert(not pcall(string.rep, "x", 1048577))
  assert(not pcall(string.find, "abc", string.rep("z?",40).."y"))
  return string.format("%d:%s",12,"OK")
end}
`
	s, c, _ := scriptClient(t, script)
	s.mu.Lock()
	defer s.mu.Unlock()
	if opts := c.script.l.Options; opts.RegistryMaxSize == 0 || opts.RegistryMaxSize < opts.RegistrySize {
		t.Fatal("missing registry bound")
	}
	out, err := s.call(c, "client.action", M{"action": "check"})
	if err != nil || out["result"] != "12:OK" {
		t.Fatal(out, err)
	}
	out, err = RunClientScript("test", script, M{"action": "check"}, func(string, M) (M, error) {
		t.Fatal("unexpected control request")
		return nil, nil
	})
	if err != nil || out["result"] != "12:OK" {
		t.Fatal(out, err)
	}
}

func TestLuaClientBudgetIsolated(t *testing.T) {
	s, c, _ := scriptClient(t, `
rootplex.action{name="check",run=function()
  assert(("a"):rep(3)=="aaa")
  return true
end}
`)
	s.mu.Lock()
	defer s.mu.Unlock()
	// Charge against a tiny remaining balance without creating big values.
	c.script.l.SetContext(t.Context())
	c.script.stringBudget = 2
	if err := c.script.l.DoString(`string.rep("a",3)`); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Fatalf("expected a budget error, got %v", err)
	}
	if _, err := s.call(c, "client.action", M{"action": "check"}); err != nil {
		t.Fatalf("new invocation retained old budget: %v", err)
	}
	cfg, err := s.compile("init.lua", []any{M{"source": `assert(#string.rep("x",1048577)==1048577)`}})
	if err != nil {
		t.Fatal("client limits changed local configuration", err)
	}
	cfg.close()
}
