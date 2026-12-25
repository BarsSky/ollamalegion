package balancer

// lockorder_transitive_r1120_test.go — R1120 (2026-12-25): сторож не только
// прямых, но и ТРАНЗИТИВНЫХ рекурсивных захватов p.mu.
//
// ЗАЧЕМ. R284 ловит пары «держит p.mu → вызывает p.method, который прямо берёт
// p.mu». Живой дедлок второго стенда 2026-12-25 прошёл мимо этого сторожа:
//   - cannotHostModelR304 → isGroupWorkerR92 → derivedBackendGroupsFromRolesR1013
//     → donorServingLayersR885 → GetBackend;
//   - backendRejectionsR460 → sessionMoveKeepsWindowNeedR480 → GetBackend;
//   - findLessLoadedBackendAnyWhere → warmupModel → GetBackend.
// Ни один из промежуточных методов сам p.mu не берёт — до GetBackend цепочка
// доходит только транзитивно.
//
// ПРАВИЛО. Под удерживаемым p.mu (RLock/Lock) нельзя синхронно вызывать метод,
// который сам или через цепочку синхронных p.method-вызовов берёт p.mu.
// Горутины и func-литералы не наследуют блокировку и в граф не входят: иначе
// `go`/callbacks давали бы ложные срабатывания (scheduleSave → SaveState).
//
// Это статический сторож исходников, а не runtime-тест: он ловит класс дефекта
// на CI до того, как он снова остановит стенд.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func isProxyMutexCallR1120(call *ast.CallExpr, method string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != method {
		return false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := inner.X.(*ast.Ident)
	if !ok {
		return false
	}
	return id.Name == "p" && inner.Sel.Name == "mu"
}

func proxyMethodCallR1120(call *ast.CallExpr) (string, bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "p" {
		return "", false
	}
	return sel.Sel.Name, true
}

func proxyReceiverR1120(fd *ast.FuncDecl) bool {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return false
	}
	t := fd.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	id, ok := t.(*ast.Ident)
	return ok && id.Name == "Proxy"
}

// collectSyncProxyCallsR1120 собирает синхронные вызовы p.<method> в теле
// метода. Тела `go ...` и func-литералов пропускаются: они выполняются не под
// блокировкой вызывающего.
func collectSyncProxyCallsR1120(body *ast.BlockStmt, out map[string]bool) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			return false
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if name, ok := proxyMethodCallR1120(x); ok {
				out[name] = true
			}
		}
		return true
	})
}

// directProxyLockR1120 — берёт ли метод p.mu синхронно (не в горутине и не в
// func-литерале).
func directProxyLockR1120(body *ast.BlockStmt) bool {
	if body == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt, *ast.FuncLit:
			return false
		case *ast.CallExpr:
			for _, m := range []string{"Lock", "RLock", "TryLock", "TryRLock"} {
				if isProxyMutexCallR1120(x, m) {
					found = true
				}
			}
		}
		return true
	})
	return found
}

// walkLockDepthR1120 — глубина удержания p.mu по порядку операторов.
func walkLockDepthR1120(n ast.Node, depth int, cur string, findings map[string]bool, lockers map[string]bool) int {
	if n == nil {
		return depth
	}
	switch x := n.(type) {
	case *ast.BlockStmt:
		for _, stmt := range x.List {
			depth = walkLockDepthR1120(stmt, depth, cur, findings, lockers)
		}
		return depth
	case *ast.ExprStmt:
		return walkLockDepthR1120(x.X, depth, cur, findings, lockers)
	case *ast.AssignStmt:
		for _, e := range x.Rhs {
			depth = walkLockDepthR1120(e, depth, cur, findings, lockers)
		}
		return depth
	case *ast.DeferStmt:
		for _, m := range []string{"Unlock", "RUnlock"} {
			if isProxyMutexCallR1120(x.Call, m) {
				return depth // держится до конца функции
			}
		}
		for _, a := range x.Call.Args {
			depth = walkLockDepthR1120(a, depth, cur, findings, lockers)
		}
		return depth
	case *ast.GoStmt, *ast.FuncLit:
		return depth
	case *ast.IfStmt:
		if x.Init != nil {
			depth = walkLockDepthR1120(x.Init, depth, cur, findings, lockers)
		}
		depth = walkLockDepthR1120(x.Cond, depth, cur, findings, lockers)
		a := walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
		b := depth
		if x.Else != nil {
			b = walkLockDepthR1120(x.Else, depth, cur, findings, lockers)
		}
		if a > b {
			return a
		}
		return b
	case *ast.ForStmt:
		if x.Init != nil {
			depth = walkLockDepthR1120(x.Init, depth, cur, findings, lockers)
		}
		if x.Cond != nil {
			depth = walkLockDepthR1120(x.Cond, depth, cur, findings, lockers)
		}
		depth = walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
		if x.Post != nil {
			depth = walkLockDepthR1120(x.Post, depth, cur, findings, lockers)
		}
		return depth
	case *ast.RangeStmt:
		depth = walkLockDepthR1120(x.X, depth, cur, findings, lockers)
		return walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
	case *ast.SwitchStmt:
		if x.Init != nil {
			depth = walkLockDepthR1120(x.Init, depth, cur, findings, lockers)
		}
		if x.Tag != nil {
			depth = walkLockDepthR1120(x.Tag, depth, cur, findings, lockers)
		}
		return walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
	case *ast.TypeSwitchStmt:
		if x.Init != nil {
			depth = walkLockDepthR1120(x.Init, depth, cur, findings, lockers)
		}
		if x.Assign != nil {
			depth = walkLockDepthR1120(x.Assign, depth, cur, findings, lockers)
		}
		return walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
	case *ast.SelectStmt:
		return walkLockDepthR1120(x.Body, depth, cur, findings, lockers)
	case *ast.CaseClause:
		for _, e := range x.Body {
			depth = walkLockDepthR1120(e, depth, cur, findings, lockers)
		}
		return depth
	case *ast.CommClause:
		for _, e := range x.Body {
			depth = walkLockDepthR1120(e, depth, cur, findings, lockers)
		}
		return depth
	case *ast.ReturnStmt:
		for _, r := range x.Results {
			depth = walkLockDepthR1120(r, depth, cur, findings, lockers)
		}
		return depth
	case *ast.CallExpr:
		for _, a := range x.Args {
			depth = walkLockDepthR1120(a, depth, cur, findings, lockers)
		}
		if _, ok := x.Fun.(*ast.FuncLit); ok {
			return depth
		}
		switch {
		case isProxyMutexCallR1120(x, "RLock"), isProxyMutexCallR1120(x, "TryRLock"):
			return depth + 1
		case isProxyMutexCallR1120(x, "RUnlock"):
			if depth > 0 {
				return depth - 1
			}
			return depth
		case isProxyMutexCallR1120(x, "Lock"), isProxyMutexCallR1120(x, "TryLock"):
			return depth + 1
		case isProxyMutexCallR1120(x, "Unlock"):
			if depth > 0 {
				return depth - 1
			}
			return depth
		}
		if name, ok := proxyMethodCallR1120(x); ok && depth > 0 &&
			lockers[name] && name != cur && !strings.HasSuffix(name, "Locked") {
			findings[cur+" → p."+name] = true
		}
		return depth
	case *ast.BinaryExpr:
		depth = walkLockDepthR1120(x.X, depth, cur, findings, lockers)
		return walkLockDepthR1120(x.Y, depth, cur, findings, lockers)
	case *ast.UnaryExpr:
		return walkLockDepthR1120(x.X, depth, cur, findings, lockers)
	case *ast.StarExpr:
		return walkLockDepthR1120(x.X, depth, cur, findings, lockers)
	case *ast.ParenExpr:
		return walkLockDepthR1120(x.X, depth, cur, findings, lockers)
	case *ast.SelectorExpr:
		return walkLockDepthR1120(x.X, depth, cur, findings, lockers)
	case *ast.IndexExpr:
		depth = walkLockDepthR1120(x.X, depth, cur, findings, lockers)
		return walkLockDepthR1120(x.Index, depth, cur, findings, lockers)
	case *ast.SliceExpr:
		depth = walkLockDepthR1120(x.X, depth, cur, findings, lockers)
		depth = walkLockDepthR1120(x.Low, depth, cur, findings, lockers)
		depth = walkLockDepthR1120(x.High, depth, cur, findings, lockers)
		return walkLockDepthR1120(x.Max, depth, cur, findings, lockers)
	case *ast.KeyValueExpr:
		depth = walkLockDepthR1120(x.Key, depth, cur, findings, lockers)
		return walkLockDepthR1120(x.Value, depth, cur, findings, lockers)
	case *ast.CompositeLit:
		for _, e := range x.Elts {
			depth = walkLockDepthR1120(e, depth, cur, findings, lockers)
		}
		return depth
	}
	return depth
}

// TestR1120_NoTransitiveRecursiveProxyMutex — под p.mu нельзя синхронно
// вызывать метод, который (прямо или транзитивно) снова берёт p.mu.
func TestR1120_NoTransitiveRecursiveProxyMutex(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)

	type parsed struct {
		name string
		f    *ast.File
	}
	var files []parsed
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, parsed{name: name, f: f})
	}

	direct := map[string]bool{}
	calls := map[string]map[string]bool{}
	for _, pf := range files {
		for _, d := range pf.f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !proxyReceiverR1120(fd) {
				continue
			}
			name := fd.Name.Name
			if calls[name] == nil {
				calls[name] = map[string]bool{}
			}
			if directProxyLockR1120(fd.Body) {
				direct[name] = true
			}
			collectSyncProxyCallsR1120(fd.Body, calls[name])
		}
	}
	if len(direct) == 0 {
		t.Fatal("не найдено методов, берущих p.mu — сторож сломан")
	}

	lockers := map[string]bool{}
	for name := range direct {
		lockers[name] = true
	}
	for changed := true; changed; {
		changed = false
		for name, cs := range calls {
			if lockers[name] {
				continue
			}
			for c := range cs {
				if lockers[c] {
					lockers[name] = true
					changed = true
					break
				}
			}
		}
	}

	findings := map[string]bool{}
	for _, pf := range files {
		for _, d := range pf.f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !proxyReceiverR1120(fd) {
				continue
			}
			walkLockDepthR1120(fd.Body, 0, fd.Name.Name, findings, lockers)
		}
	}
	if len(findings) == 0 {
		return
	}
	var list []string
	for f := range findings {
		list = append(list, f)
	}
	sort.Strings(list)
	t.Fatalf("транзитивный рекурсивный захват p.mu (%d). RWMutex не рекурсивен: "+
		"при ожидающем писателе вложенный RLock не выдают никогда — балансер "+
		"встаёт с lock_stuck на ping/health. Уберите p.mu-вызов из цепочки "+
		"(снимок/...Locked-вариант) или не зовите этот метод под локом:\n  %s",
		len(list), strings.Join(list, "\n  "))
}
