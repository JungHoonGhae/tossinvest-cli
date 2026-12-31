package ops

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
)

// 기능이 한쪽 표면에만 얹히는 일이 반복됐다 — 이슈 #136(공식 API 가 MCP 에만),
// #111(조건주문 게이트가 CLI 에만). ops 엔트리 추가는 구조체 리터럴 하나로
// 끝나지만 hybrid 라우팅 + 타입 커맨드는 일이 많아서, 레지스트리가 CLI 를
// 앞지르는 쪽으로 계속 기운다.
//
// 이 테스트는 통합을 강제하지 않는다 — ADR-0001 이 cmd 를 ops 로 태우지 않기로
// 결정했고 그건 유효하다. 여기서 막는 것은 **말없이 벌어지는 것**이다. 새
// official.Client 메서드가 ops 에만 노출되면 실패하고, 의도한 것이라면 아래
// 목록에 이유를 적어야 통과한다.
//
// 커버리지를 "구현했는가" 로만 세면 이 격차가 안 보인다. "CLI 에서 쓸 수
// 있는가" 로도 세야 한다.
var opsOnlyByDesign = map[string]string{
	"OrderByID": "WTS `order show` 와 식별자·status enum 이 달라 합칠 수 없다. 목록은 " +
		"`orders official` 이 상태 원문으로 보여 주고, 단건은 `ops call order` 로 조회한다.",
	"Prices": "CLI 의 `quote get`·`quote batch` 는 같은 API 를 나눠 부르는 PricesBatch 로 도달한다.",
}

var officialMethodRE = regexp.MustCompile(`func \(c \*Client\) ([A-Z]\w+)\(`)

func readAllGo(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		b.Write(data)
	}
	return b.String()
}

func TestOfficialMethodsReachableFromCLI(t *testing.T) {
	root := filepath.Join("..", "..")
	official := readAllGo(t, filepath.Join(root, "internal", "official"))
	// CLI 도달 경로 셋: hybrid 라우팅 · cmd 직접 호출 · trading 브로커 경유.
	reach := readAllGo(t, filepath.Join(root, "internal", "hybrid")) +
		readAllGo(t, filepath.Join(root, "cmd", "tossctl")) +
		readAllGo(t, filepath.Join(root, "internal", "trading"))
	opsSrc := readAllGo(t, filepath.Join(root, "internal", "ops"))

	var drifted []string
	seen := map[string]bool{}
	for _, m := range officialMethodRE.FindAllStringSubmatch(official, -1) {
		name := m[1]
		if seen[name] || name == "BaseURL" {
			continue
		}
		seen[name] = true
		call := "." + name + "("
		if strings.Contains(reach, call) {
			continue // CLI 에서 도달한다
		}
		if !strings.Contains(opsSrc, call) {
			continue // 어디에도 노출 안 됨 — 이 테스트의 관심사가 아니다
		}
		if _, ok := opsOnlyByDesign[name]; !ok {
			drifted = append(drifted, name)
		}
	}
	sort.Strings(drifted)
	if len(drifted) > 0 {
		t.Errorf(`official.Client 메서드 %v 가 ops(MCP)에만 노출돼 있다.

CLI 커맨드를 붙이거나, 의도한 것이라면 opsOnlyByDesign 에 **이유와 함께** 등록할 것.
이유 없이 목록에 넣지 말 것 — 그러면 이 테스트가 통과만 하는 장식이 된다.`, drifted)
	}
}

// 예외 목록이 낡는 것도 드리프트다. CLI 커맨드가 붙었는데 목록에 남아 있으면
// 다음 사람이 "아직 못 쓴다" 고 잘못 읽는다.
func TestOpsOnlyExceptionsAreStillAccurate(t *testing.T) {
	root := filepath.Join("..", "..")
	reach := readAllGo(t, filepath.Join(root, "internal", "hybrid")) +
		readAllGo(t, filepath.Join(root, "cmd", "tossctl")) +
		readAllGo(t, filepath.Join(root, "internal", "trading"))

	for name, why := range opsOnlyByDesign {
		if strings.TrimSpace(why) == "" {
			t.Errorf("%s: 예외에는 이유가 있어야 한다", name)
		}
		if strings.Contains(reach, "."+name+"(") {
			t.Errorf("%s: 이제 CLI 에서 도달한다 — opsOnlyByDesign 에서 빼야 한다", name)
		}
	}
}

// 반대 방향: CLI 가 쓰는 조회가 MCP 에 없는 경우. 에이전트는 카탈로그에 없는 기능을
// 없는 기능으로 여기므로, CLI 에만 두려면 이유가 있어야 한다.
var cliOnlyByDesign = map[string]string{
	"Broker":            "조회가 아니라 주문 경로를 고르는 내부 연결이다. MCP 주문은 OfficialBroker 만 쓴다.",
	"Official":          "공식 클라이언트를 꺼내는 접근자다.",
	"ResolveAccountSeq": "`openapi login` 이 계좌 순번을 정할 때만 쓴다.",
	"Stream":            "실시간 스트리밍은 요청 하나에 응답 하나인 MCP 도구 호출로 전달할 수 없다.",
	"StreamWithRetry":   "실시간 스트리밍은 요청 하나에 응답 하나인 MCP 도구 호출로 전달할 수 없다.",

	"StartOpenAPIKeyIssue":    "키 발급은 비밀 키를 화면에 보여 주는 절차라 에이전트 대화에 남기지 않는다.",
	"CompleteOpenAPIKeyIssue": "키 발급은 비밀 키를 화면에 보여 주는 절차라 에이전트 대화에 남기지 않는다.",
	"OpenAPIKeyIssueStatus":   "키 발급 절차의 한 단계다.",
	"OpenAPIKeyTerms":         "키 발급 절차의 한 단계다. 약관 동의는 사람이 한다.",
	"OpenAPIClientInfo":       "키 발급·점검 절차의 한 단계다.",

	"GetQuotes":           "`quote` 가 부르는 GetQuote 가 종목 하나짜리 GetQuotes 다.",
	"GetStockNews":        "`quote news` 는 CLI 에 먼저 들어왔다. MCP 추가는 별도 작업이다.",
	"GetStockFilings":     "`quote filings` 는 CLI 에 먼저 들어왔다. MCP 추가는 별도 작업이다.",
	"GetStockTargetPrice": "`quote target-price` 는 CLI 에 먼저 들어왔다. MCP 추가는 별도 작업이다.",

	"GetExchangeRates":                  "`exchange_rate` 가 통화쌍 하나의 공식 환율을 준다.",
	"ListCompletedOrders":               "`completed_orders` 가 기간·페이지를 받는 메서드로 같은 주문을 준다.",
	"FindOrderWithAliases":              "`order show` 가 정정 전 주문번호를 따라가는 보조다. MCP 는 `order` 와 목록 조회로 찾는다.",
	"FindCompletedOrderFromLineageHint": "`order show` 가 정정 전 주문번호를 따라가는 보조다. MCP 는 `order` 와 목록 조회로 찾는다.",
	"OfficialOrders":                    "`orders` 가 같은 엔드포인트를 official.Client.Orders 로 직접 부른다.",
	"TransactionLedger":                 "`transaction_ledger` 가 같은 엔드포인트를 official.Client.Transactions 로 직접 부른다.",
}

// opsServices 는 ops 핸들러가 부르는 서비스다. 여기서 쓰는 메서드도 MCP 에서 도달한다.
var opsServices = []string{"hiddenholding", "history", "openapiip", "papertrading", "pricealert", "trading", "watchlist"}

func clientMethods(t *testing.T, packages ...string) map[string]bool {
	t.Helper()
	methods := map[string]bool{}
	for _, pkg := range packages {
		for _, m := range officialMethodRE.FindAllStringSubmatch(readAllGo(t, filepath.Join("..", pkg)), -1) {
			methods[m[1]] = true
		}
	}
	return methods
}

func opsReach(t *testing.T) string {
	t.Helper()
	src := readAllGo(t, ".")
	for _, service := range opsServices {
		src += readAllGo(t, filepath.Join("..", service))
	}
	return src
}

func TestCLIAndMCPReachTheSameMethods(t *testing.T) {
	t.Parallel()
	cli := readAllGo(t, filepath.Join("..", "..", "cmd", "tossctl"))
	for _, service := range opsServices {
		cli += readAllGo(t, filepath.Join("..", service))
	}
	mcp := opsReach(t)

	uses := func(src, name string) bool {
		return strings.Contains(src, "."+name+"(") ||
			regexp.MustCompile(`\.client\.`+name+`\b`).MatchString(src) // 메서드 값
	}
	compare := func(methods map[string]bool, from, to string, exceptions map[string]string, listName string) {
		t.Helper()
		var missing []string
		for name := range methods {
			if !uses(from, name) || uses(to, name) {
				if _, stale := exceptions[name]; stale {
					t.Errorf("%s: 더는 예외가 아니다 — %s 에서 빼야 한다", name, listName)
				}
				continue
			}
			if exceptions[name] == "" {
				missing = append(missing, name)
			}
		}
		for name := range exceptions {
			if !methods[name] {
				t.Errorf("%s: 없는 메서드다 — %s 에서 빼야 한다", name, listName)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("메서드 %v 가 한쪽 표면에만 있다. 다른 쪽에도 붙이거나 %s 에 이유를 적을 것.", missing, listName)
		}
	}
	compare(clientMethods(t, "client", "official", "hybrid"), cli, mcp, cliOnlyByDesign, "cliOnlyByDesign")
	// official 메서드의 이 방향은 TestOfficialMethodsReachableFromCLI 가 본다.
	compare(clientMethods(t, "client"), mcp, cli, nil, "예외 목록")
}

var (
	snakeNameRE = regexp.MustCompile(`\b[a-z]+(?:_[a-z0-9]+)+\b`)
	jsonTagRE   = regexp.MustCompile("json:\"([a-z0-9_]+)")
	literalRE   = regexp.MustCompile(`"([A-Za-z0-9_]+)"`)
)

// 설명이 가리키는 이름은 실제로 부를 수 있는 기능, 파라미터, 응답 필드여야 한다.
// 없는 기능을 안내하면 에이전트는 그 이름으로 호출하고 실패한다.
func TestDescriptionsNameThingsThatExist(t *testing.T) {
	t.Parallel()
	catalog := NewCatalog(featuregate.PaperTrading)
	known := map[string]bool{}
	for _, pkg := range append([]string{"domain", "ops"}, opsServices...) {
		for _, m := range jsonTagRE.FindAllStringSubmatch(readAllGo(t, filepath.Join("..", pkg)), -1) {
			known[m[1]] = true
		}
	}
	// 세션 구분이나 종류처럼 필드가 아닌 값은 클라이언트 코드의 문자열로 확인한다.
	for _, pkg := range []string{"client", "official"} {
		for _, m := range literalRE.FindAllStringSubmatch(readAllGo(t, filepath.Join("..", pkg)), -1) {
			known[strings.ToLower(m[1])] = true
		}
	}
	operations := catalog.List("", 0)
	for _, op := range operations {
		known[op.ID] = true
		for _, p := range op.Params {
			known[p.Name] = true
		}
	}
	for _, op := range operations {
		texts := []string{op.Summary}
		for _, p := range op.Params {
			texts = append(texts, p.Desc)
		}
		for _, name := range snakeNameRE.FindAllString(strings.Join(texts, "\n"), -1) {
			if !known[name] {
				t.Errorf("%s 의 설명이 없는 이름 %q 를 가리킨다", op.ID, name)
			}
		}
	}
}
