package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 端到端：本地服务器提供测试清单+blob，走真实 UpdateCheck/UpdateStart 全流程。
// 测完即删（临时文件），不碰线上、不碰发布包。
//
// 覆盖范围：地图包更新（程序本体不提供在线更新，nav 段存在也不会被采纳）。
// 素材刻意避开 protectedMapFiles，否则会被保护名单拦下、永远判为"不需要更新"。
func TestE2EUpdateLocalServer(t *testing.T) {
	work := t.TempDir()
	// 旧版地图文件（内容与清单哈希不同 → 判定需要更新）
	if err := os.MkdirAll(filepath.Join(work, "app", "js"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(work, "app", "js", "live.js"), "OLD-LIVE-JS")
	writeFile(t, filepath.Join(work, "app", "map_config.json"), "OLD-MAP-CONFIG")

	// 新版内容（与 RELEASE/update/files 里的 blob 一致）
	newMap := map[string]string{
		"js/live.js":      "NEW-LIVE-JS-CONTENT",
		"map_config.json": "NEW-MAP-CONFIG",
	}
	// nav 段：程序本体更新已移除，这里放一条只为验证它会被忽略
	newNav := map[string]string{
		"data/progress_points.json": "NEW-PROGRESS-POINTS-CONTENT",
	}
	blobs := map[string][]byte{}
	for _, v := range newMap {
		blobs[shaBytes([]byte(v))] = []byte(v)
	}
	for _, v := range newNav {
		blobs[shaBytes([]byte(v))] = []byte(v)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/manifest.json") {
			m := map[string]any{
				"schema":   1,
				"filesUrl": srv.URL + "/files/",
				"nav": map[string]any{
					"version": "v9.9.9-test",
					"files": []map[string]any{
						{"p": "data/progress_points.json", "h": shaBytes([]byte(newNav["data/progress_points.json"])), "s": len(newNav["data/progress_points.json"])},
					},
				},
				"map": map[string]any{
					"version":  "v9.9.9-test",
					"filesUrl": srv.URL + "/app/",
					"urlMode":  "path",
					"files": []map[string]any{
						{"p": "js/live.js", "h": shaBytes([]byte(newMap["js/live.js"])), "s": len(newMap["js/live.js"])},
						{"p": "map_config.json", "h": shaBytes([]byte(newMap["map_config.json"])), "s": len(newMap["map_config.json"])},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(m)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/files/") {
			h := strings.TrimPrefix(r.URL.Path, "/files/")
			if b, ok := blobs[h]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/app/") {
			name := strings.TrimPrefix(r.URL.Path, "/app/")
			if b, ok := newMap[name]; ok {
				w.Write([]byte(b))
				return
			}
			http.NotFound(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("TOTKNAVI_UPDATE_BASE", srv.URL+"/")

	a := testApp(t, work)

	// 1. 检查更新：只认地图，nav 段即使有文件也不参与
	a.UpdateCheck()
	waitUpd(t, a, 10*time.Second)
	st := a.UpdateState()
	t.Logf("CHECK: phase=%v navReady=%v mapReady=%v files=%v bytes=%v msg=%v err=%v",
		st["phase"], st["navReady"], st["mapReady"], st["filesTotal"], st["bytesTotal"], st["msg"], st["checkErr"])
	if st["navReady"] != false {
		t.Fatalf("程序本体不应判定可更新，实际 %v", st["navReady"])
	}
	if st["mapReady"] != true {
		t.Fatalf("地图应判定需要更新，实际 %v", st["mapReady"])
	}

	// 2. 程序本体更新必须被拒绝
	a.UpdateStart("nav")
	waitUpd(t, a, 10*time.Second)
	st = a.UpdateState()
	if st["phase"] == "done" {
		t.Fatalf("程序本体更新应被拒绝，实际完成：%v", st)
	}
	t.Logf("NAV REJECTED: %v", st["error"])

	// 3. 地图更新
	a.UpdateStart("map")
	waitUpd(t, a, 10*time.Second)
	st = a.UpdateState()
	t.Logf("MAP UPDATE: phase=%v files=%v msg=%v err=%v", st["phase"], st["filesDone"], st["msg"], st["error"])
	if st["phase"] != "done" {
		t.Fatalf("地图更新应完成，实际 %v / %v", st["phase"], st["error"])
	}
	// 设计：下载完不自动替换，新内容落在 pending，工作目录保持旧内容直到用户点重启
	mapPend := filepath.Join(work, ".update", "pending", "map", "js", "live.js")
	if pb, err := os.ReadFile(mapPend); err != nil || string(pb) != newMap["js/live.js"] {
		t.Fatalf("地图 pending 内容不对：got=%q err=%v", pb, err)
	}
	if st["pendingRestart"] != true {
		t.Fatalf("应提示重启生效，实际 %v", st["pendingRestart"])
	}

	// 4. 重启落地：applyPendingAll 替换地图目录文件 + 留备份
	if err := applyPendingAll(a); err != nil {
		t.Fatalf("应用待更新失败：%v", err)
	}
	mapGot, err := os.ReadFile(filepath.Join(work, "app", "js", "live.js"))
	if err != nil || string(mapGot) != newMap["js/live.js"] {
		t.Fatalf("重启后地图未生效：got=%q err=%v", mapGot, err)
	}
	// 备份目录应存在且含旧文件内容
	backs, _ := filepath.Glob(filepath.Join(work, ".update", "backup-*"))
	if len(backs) == 0 {
		t.Fatal("应有备份目录")
	}
	bk, _ := os.ReadFile(filepath.Join(backs[0], "js", "live.js"))
	if string(bk) != "OLD-LIVE-JS" {
		t.Fatalf("备份内容应是旧文件，实际 %q", bk)
	}
	t.Logf("APPLY OK: 重启后新内容生效、旧文件进备份 %s", filepath.Base(backs[0]))

	// 5. 保护名单：本分支改过的地图文件不允许被更新覆盖
	protectedWork := t.TempDir()
	writeFile(t, filepath.Join(protectedWork, "app", "index.html"), "LOCAL-FORK-INDEX")
	writeFile(t, filepath.Join(protectedWork, "app", "js", "app.js"), "LOCAL-FORK-APP-JS")
	a3 := testApp(t, protectedWork)
	protSec := &updSection{Version: "v9", Files: []updEntry{
		{Path: "index.html", Hash: shaBytes([]byte("UPSTREAM-INDEX")), Size: int64(len("UPSTREAM-INDEX"))},
		{Path: "js/app.js", Hash: shaBytes([]byte("UPSTREAM-APP-JS")), Size: int64(len("UPSTREAM-APP-JS"))},
	}}
	if need, _ := localPlan(a3.mapRoot(), protSec, false); len(need) != 0 {
		t.Fatalf("保护名单内的文件不应进入待更新列表，实际 %d 项", len(need))
	}
	t.Logf("PROTECT OK: index.html / js/app.js 被保护名单拦下")

	// 6. 损坏包拒绝：让 blob 返回错误内容，校验应失败且不落地
	corruptWork := t.TempDir()
	writeFile(t, filepath.Join(corruptWork, "app", "js", "live.js"), "OLD")
	a2 := testApp(t, corruptWork)
	// 直接调 runUpdate，blob 服务器返回内容与哈希不符
	sec := &updSection{Version: "v9", Files: []updEntry{
		{Path: "js/live.js", Hash: shaBytes([]byte("EXPECTED")), Size: int64(len("EXPECTED"))},
	}}
	err = a2.runUpdate("map", sec, a2.mapRoot(), sec.Files, int64(sec.Files[0].Size))
	if err == nil {
		t.Fatal("损坏包应被拒绝（下载 404 或校验失败），实际成功")
	}
	got, _ := os.ReadFile(filepath.Join(corruptWork, "app", "js", "live.js"))
	if string(got) != "OLD" {
		t.Fatalf("损坏包不应改动工作目录，实际 %q", got)
	}
	t.Logf("CORRUPT OK: 哈希不符被拒、工作目录未动：%v", err)
	t.Logf("E2E ALL OK: 检查→拒绝程序更新→地图更新→重启落地→备份→保护名单→损坏拒绝，全流程通")
}

func waitUpd(t *testing.T, a *App, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := a.UpdateState()
		if st["busy"] == false {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("更新流程超时")
}
