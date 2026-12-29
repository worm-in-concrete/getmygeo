package uci

import "testing"

func newConfig() *Config {
	return &Config{
		TmpDirs:    []string{"/tmp/getmygeo"},
		OutputDirs: []string{"/etc/dae"},
		ConfigDirs: []string{"/etc/dae/config.d"},
	}
}

func TestAddList(t *testing.T) {
	c := newConfig()

	if err := c.AddList(&List{Name: "discord", URL: "https://x"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if len(c.Lists) != 1 {
		t.Fatalf("lists = %d", len(c.Lists))
	}

	// Дубль.
	err := c.AddList(&List{Name: "discord", URL: "https://y"})
	if err == nil {
		t.Fatal("expected duplicate error")
	}

	// Плохое имя.
	err = c.AddList(&List{Name: "bad name", URL: "https://x"})
	if err == nil {
		t.Fatal("expected invalid name error")
	}

	// Без URL.
	err = c.AddList(&List{Name: "nourl"})
	if err == nil {
		t.Fatal("expected url required")
	}
}

func TestReplaceList_Rename(t *testing.T) {
	c := newConfig()
	_ = c.AddList(&List{Name: "discord", URL: "https://x"})
	_ = c.AddGroup(&Group{Name: "media"})
	_ = c.SetListGroup("discord", "media")

	if err := c.ReplaceList("discord", &List{Name: "discord-chat", URL: "https://x"}); err != nil {
		t.Fatalf("rename: %v", err)
	}

	if c.FindList("discord") != nil {
		t.Error("old name still present")
	}
	if c.FindList("discord-chat") == nil {
		t.Error("new name not found")
	}
	if len(c.Groups[0].Members) != 1 || c.Groups[0].Members[0] != "discord-chat" {
		t.Errorf("group member not updated: %v", c.Groups[0].Members)
	}
}

func TestReplaceList_Conflict(t *testing.T) {
	c := newConfig()
	_ = c.AddList(&List{Name: "a", URL: "https://a"})
	_ = c.AddList(&List{Name: "b", URL: "https://b"})

	err := c.ReplaceList("a", &List{Name: "b", URL: "https://a"})
	if err == nil {
		t.Fatal("expected conflict error")
	}
}

func TestRemoveList_CleansGroups(t *testing.T) {
	c := newConfig()
	_ = c.AddList(&List{Name: "a", URL: "https://a"})
	_ = c.AddList(&List{Name: "b", URL: "https://b"})
	_ = c.AddGroup(&Group{Name: "g"})
	_ = c.SetListGroup("a", "g")
	_ = c.SetListGroup("b", "g")

	if err := c.RemoveList("a"); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if len(c.Lists) != 1 || c.Lists[0].Name != "b" {
		t.Errorf("lists = %+v", c.Lists)
	}
	if len(c.Groups[0].Members) != 1 || c.Groups[0].Members[0] != "b" {
		t.Errorf("members = %v", c.Groups[0].Members)
	}
}

func TestSetListGroup(t *testing.T) {
	c := newConfig()
	_ = c.AddList(&List{Name: "x", URL: "https://x"})
	_ = c.AddGroup(&Group{Name: "a"})
	_ = c.AddGroup(&Group{Name: "b"})

	_ = c.SetListGroup("x", "a")
	if c.FindGroup("a").Members[0] != "x" {
		t.Error("not in a")
	}

	_ = c.SetListGroup("x", "b")
	if len(c.FindGroup("a").Members) != 0 {
		t.Error("still in a")
	}
	if c.FindGroup("b").Members[0] != "x" {
		t.Error("not in b")
	}

	_ = c.SetListGroup("x", "")
	if len(c.FindGroup("b").Members) != 0 {
		t.Error("still in b after ungrouped")
	}

	// Несуществующая группа.
	err := c.SetListGroup("x", "nosuch")
	if err == nil {
		t.Fatal("expected unknown group error")
	}
}

func TestGroupRename(t *testing.T) {
	c := newConfig()
	_ = c.AddGroup(&Group{Name: "media"})
	_ = c.AddGroup(&Group{Name: "work"})

	if err := c.ReplaceGroup("media", "work"); err == nil {
		t.Fatal("expected conflict")
	}
	if err := c.ReplaceGroup("media", "video"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if c.FindGroup("video") == nil {
		t.Error("renamed group not found")
	}
}

func TestValidGroupName_NoDots(t *testing.T) {
	// Точка запрещена в именах групп.
	if ValidGroupName("media.tv") {
		t.Error("dot should be rejected")
	}
	// В именах списков — разрешена.
	if !ValidListName("media.tv") {
		t.Error("dot should be allowed in list names")
	}
}

func TestValidateProxyAndHeaders(t *testing.T) {
	for _, good := range []string{"", "http://127.0.0.1:8080", "https://proxy.example:443", "socks5://127.0.0.1:1080", "socks5h://u:p@127.0.0.1:1080"} {
		if err := ValidateProxy(good); err != nil {
			t.Errorf("ValidateProxy(%q) unexpected error: %v", good, err)
		}
	}
	for _, bad := range []string{"ftp://127.0.0.1:21", "http://", "http://127.0.0.1\r\n"} {
		if err := ValidateProxy(bad); err == nil {
			t.Errorf("ValidateProxy(%q) expected error", bad)
		}
	}
	if err := ValidateHeaders([]string{"Authorization: Bearer abc", "Accept: text/plain, */*"}); err != nil {
		t.Errorf("valid headers rejected: %v", err)
	}
	for _, bad := range []string{"NoColon", ": val", "Bad Name: val", "Host: evil", "X-A: b\r\nX-C: d"} {
		if err := ValidateHeaders([]string{bad}); err == nil {
			t.Errorf("ValidateHeaders(%q) expected error", bad)
		}
	}
}

func TestValidatePhase3ListOptions(t *testing.T) {
	good := &List{
		Name:       "phase3",
		Sources:    []string{"https://example.com/a.txt"},
		SelectTag:  "cn",
		AttrFilter: []string{"@cn", "@-ads"},
		Include:    []string{"full:ok.example"},
		Exclude:    []string{"cidr:10.0.0.0/24"},
		Aggregate:  true,
		SplitMode:  "domain",
	}
	if err := ValidateList(good); err != nil {
		t.Fatalf("valid Phase 3 list rejected: %v", err)
	}

	bads := []*List{
		{Name: "bad-split", URL: "https://x", SplitMode: "both"},
		{Name: "bad-attr", URL: "https://x", AttrFilter: []string{"@bad/attr"}},
		{Name: "bad-inc", URL: "https://x", Include: []string{"regexp:[unclosed"}},
		{Name: "bad-exc", URL: "https://x", Exclude: []string{"ok\x00bad"}},
		{Name: "bad-src", Sources: []string{"https://x\n"}},
		{Name: "bad-tag", URL: "https://x", SelectTag: "cn\n"},
		{Name: "bad-fmt-ver", URL: "https://x", OutType: "json", FormatVersion: 4},
		{Name: "bad-fmt-tgt", URL: "https://x", OutType: "dnsmasq", FormatTarget: "bad\n"},
	}
	for _, l := range bads {
		if err := ValidateList(l); err == nil {
			t.Errorf("expected error for %s", l.Name)
		}
	}
}

func TestValidateHook(t *testing.T) {
	goods := []*Hook{
		{Name: "h1", Enabled: true, Type: "service", Target: "dnsmasq", Action: "reload", Debounce: 5},
		{Name: "h2", Enabled: true, Type: "dae", Action: "restart"},
		{Name: "h3", Enabled: true, Type: "shell", Command: "echo updated"},
		{Name: "h4", Enabled: true, Type: "script", Target: "/etc/getmygeo/hook.sh"},
	}
	for _, h := range goods {
		if err := ValidateHook(h); err != nil {
			t.Errorf("valid hook %s rejected: %v", h.Name, err)
		}
	}

	bads := []*Hook{
		{Name: "bad name", Type: "dae"},
		{Name: "bad-type", Type: "exec"},
		{Name: "bad-svc-trav", Type: "service", Target: "../bin/sh", Action: "reload"},
		{Name: "bad-svc-slash", Type: "service", Target: "a/b", Action: "reload"},
		{Name: "bad-svc-dot", Type: "service", Target: ".hidden", Action: "reload"},
		{Name: "bad-dae-act", Type: "dae", Action: "stop"},
		{Name: "bad-shell-empty", Type: "shell", Command: "   "},
		{Name: "bad-shell-nul", Type: "shell", Command: "echo\x00bad"},
		{Name: "bad-debounce", Type: "dae", Debounce: 301},
	}
	for _, h := range bads {
		if err := ValidateHook(h); err == nil {
			t.Errorf("expected error for %s", h.Name)
		}
	}
}

func TestHooksSyncOnRenameAndRemove(t *testing.T) {
	c := newConfig()
	_ = c.AddList(&List{Name: "a", URL: "https://a"})
	_ = c.AddList(&List{Name: "b", URL: "https://b"})
	_ = c.AddGroup(&Group{Name: "vpn"})
	_ = c.AddGroup(&Group{Name: "lan"})
	c.Hooks = []Hook{
		{
			Name:    "h1",
			Enabled: true,
			Type:    "dae",
			Lists:   []string{"a", "b"},
			Groups:  []string{"vpn", "lan"},
		},
	}

	if err := c.ReplaceList("a", &List{Name: "a2", URL: "https://a"}); err != nil {
		t.Fatalf("ReplaceList rename: %v", err)
	}
	if len(c.Hooks[0].Lists) != 2 || c.Hooks[0].Lists[0] != "a2" || c.Hooks[0].Lists[1] != "b" {
		t.Fatalf("hook lists after list rename = %v", c.Hooks[0].Lists)
	}

	if err := c.RemoveList("a2"); err != nil {
		t.Fatalf("RemoveList: %v", err)
	}
	if len(c.Hooks[0].Lists) != 1 || c.Hooks[0].Lists[0] != "b" {
		t.Fatalf("hook lists after list remove = %v", c.Hooks[0].Lists)
	}

	if err := c.ReplaceGroup("vpn", "proxy"); err != nil {
		t.Fatalf("ReplaceGroup rename: %v", err)
	}
	if len(c.Hooks[0].Groups) != 2 || c.Hooks[0].Groups[0] != "proxy" || c.Hooks[0].Groups[1] != "lan" {
		t.Fatalf("hook groups after group rename = %v", c.Hooks[0].Groups)
	}

	if err := c.RemoveGroup("proxy"); err != nil {
		t.Fatalf("RemoveGroup: %v", err)
	}
	if len(c.Hooks[0].Groups) != 1 || c.Hooks[0].Groups[0] != "lan" {
		t.Fatalf("hook groups after group remove = %v", c.Hooks[0].Groups)
	}
}

func TestListTargetOverlapAndDotNames(t *testing.T) {
	c := newConfig()
	for _, bad := range []string{".", ".."} {
		if ValidListName(bad) {
			t.Errorf("ValidListName(%q) = true, want false", bad)
		}
		if err := c.AddList(&List{Name: bad, URL: "https://x"}); err == nil {
			t.Errorf("AddList(%q) unexpectedly succeeded", bad)
		}
	}

	if err := c.AddList(&List{Name: "alpha", URL: "https://a", OutType: "dat"}); err != nil {
		t.Fatalf("add alpha: %v", err)
	}
	// alpha (implicit .dat) collides with explicit alpha.dat (dat).
	if err := c.AddList(&List{Name: "alpha.dat", URL: "https://b", OutType: "dat"}); err == nil {
		t.Fatalf("expected target overlap error for alpha vs alpha.dat")
	}
	// Unset OutType defaults to dat too and collides with alpha.
	if err := c.AddList(&List{Name: "alpha.dat", URL: "https://b"}); err == nil {
		t.Fatalf("expected target overlap error for implicit dat vs alpha")
	}
	// Different name produces distinct file and succeeds.
	if err := c.AddList(&List{Name: "beta", URL: "https://b", OutType: "dat"}); err != nil {
		t.Fatalf("add beta: %v", err)
	}
	// ReplaceList cannot steer beta onto alpha's target path.
	if err := c.ReplaceList("beta", &List{Name: "beta", URL: "https://b", OutType: "dat", Path: ""}); err != nil {
		t.Fatalf("self replace failed: %v", err)
	}
	if err := c.ReplaceList("beta", &List{Name: "alpha.dat", URL: "https://b", OutType: "dat"}); err == nil {
		t.Fatalf("expected ReplaceList target overlap error")
	}
}
