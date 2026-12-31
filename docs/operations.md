# Operations

운영 측면의 가이드 — API 회귀 감시 cron 설정, 알림 채널 등.

## 자동 PR 운영

- **Repository Metadata**: 매일 08:17 KST에 통계·스타 차트·후원자를 한 PR로 갱신합니다.
  다운로드는 매일 관측하며, 미병합 PR의 이전 관측도 보존합니다. 별·포크 과거 값은 현재
  남아 있는 목록으로 역산한 값이라 취소·삭제 시 과거 행도 바뀔 수 있습니다.
- **Daily Monitor**: 하루 두 번 API 생존과 공식 스펙을 확인합니다. 실제 스펙·지원 범위
  마커 변경만 PR로 남깁니다. **WTS API Monitor**의 주간 웹 빌드·APK 후보 감시는 유지합니다.
- 각 자동화는 생성 전에 같은 종류의 열린 bot PR을 재사용하고 최신 main을 정상 병합합니다.
  force-push는 하지 않으며, 충돌·중복 PR·예상 밖 파일·외부 PR은 중단하여 사람이 검토합니다.
- main이 바뀌면 **Refresh Automation PRs**가 허용된 데이터 PR만 최신화합니다.
  GITHUB_TOKEN 자동 병합은 후속 push workflow를 만들지 않으므로 6시간마다 복구 점검도 합니다.
  열린 대상이 없으면 브랜치 체크아웃·생성·CI 실행 없이 종료합니다.
  실제 pull_request CI의 실행 승인을 처리하며, 최신 main 기준 필수 검사를 통과해야 병합됩니다.
  CI 생략 커밋이나 별도 dispatch 검사로 우회하지 않습니다.
- Renovate(호스팅 앱, 설정은 `renovate.json`)가 매주 화요일 오전 minor/patch를 생태계별로 묶어
  올립니다. 출시 후 3일이 지난 버전만 고르며, 최신 main 기준 필수 검사를 통과해야 병합됩니다.
  - 자동 병합: 웹사이트·Actions 묶음, 잠금 파일 갱신, Go 패치. Go 패치는 표준 라이브러리
    취약점이 govulncheck로 모든 PR을 막지 않도록 일정·출시 대기 없이 바로 올립니다.
  - 사람이 병합: Go 의존성과 Python 묶음. Go 의존성은 배포 바이너리에 들어갑니다.
  - 대시보드 승인 후 PR 생성: 메이저, Go 마이너, `tools/asc/requirements.txt`. 이 파일은
    `uv pip compile` 산출물이라 줄 단위 갱신을 피합니다. 보안 패치는 승인 없이 바로 열립니다.
  - Node 타입 major는 문서 서버의 Node 24에 맞춰 올리지 않습니다.
  - `pnpm.overrides`의 `이름@메이저` 항목은 Renovate가 건드리지 못합니다. 정확한 버전으로 고정하면
    패치가 막히므로 캐럿 범위로 적습니다.

실패하면 Actions 로그와 해당 PR의 최신 SHA를 확인하세요. 충돌을 강제로 덮거나 PR을
반복 생성하지 말고 기존 PR을 수정하거나, 관측값을 대체 PR에 보존한 뒤 정리합니다.

## WTS build + 일반 Toss Android 버전 감시

저장소의 주간 `WTS API Monitor` workflow는 서로 다른 두 접근 경로를 함께 보되 섞지 않습니다.

- **증권 WTS**: root build ID, 라우트별 rolling deploy에서 관측한 active `build_ids` 집합,
  chunk 수, endpoint 추가·삭제를 `docs/reverse-engineering/wts-endpoints.json`과 비교합니다.
  root ID가 같아도 active 집합이 바뀌면 이전/현재 집합을 Discord 알림에 표시합니다. 수집
  결과가 기존 endpoint의 75% 아래로 급감하거나 root build ID/manifest를 확인할 수 없으면
  부분 fetch로 판정해 카탈로그를 덮어쓰지 않습니다. gzip 번들은 해제한 뒤 분석하며,
  압축 본문과 해제한 본문 각각에 크기 제한을 적용합니다. 총 수집 예산에는 둘 다 포함하고,
  손상된 gzip이나 지원하지 않는 Content-Encoding은 수집 실패로 처리합니다.
  청크는 route HTML과 build manifest뿐 아니라 webpack 런타임의 지연 로딩 목록에서도 찾습니다.
  목록 형태를 못 읽으면 수집을 실패시키고, 목록에만 있는데 서버에 없는(404) 청크는 10개까지
  허용하며 `limitations.lazy_chunks_404_count`에 남깁니다. 같은 경로의 메서드 변경
  (예: GET → GET,POST)도 알리며, 토스 내부 test·mock 경로는 카탈로그에 넣지 않습니다.
- **모바일 웹 `mts.tossinvest.com`**: Next가 아니라 앱별로 따로 배포되는 구조라, 첫 HTML의
  importmap에 적힌 청크를 모두 읽고 그 목록의 해시를 `mts-…` build ID로 씁니다. 웹에 없는
  경로만 `sources: ["mts"]`로 추가합니다. mts는 `wts-*`가 아닌 `api`·`cert-api`·`info-api`를
  부르므로 `bundle_present`는 false이고, WTS 세션으로 호출되는지는 확인하지 않았습니다.
  `probe_candidates.py`도 이 경로는 건너뜁니다.
- **일반 Toss Android 앱**: `viva.republica.toss`의 공개 배포 후보 버전을
  `docs/reverse-engineering/android-app.json`의 마지막 정적 감사본과 비교합니다. Google Play가
  안정적인 기계용 version 필드를 제공하지 않아 APKPure 메타데이터를 **비신뢰 후보 신호**로만
  사용합니다. 후보가 감사본보다 새로우면 `audit_status=stale`로 알리지만, 다운로드·package 및
  서명 연속성 검증·정적 분석 전에는 감사 완료 버전으로 승격하지 않습니다.

```bash
ANDROID_DIFF_OUT=/tmp/android_diff.json python3 tools/android_app_monitor.py
jq . /tmp/android_diff.json
```

`metadata_source`는 실제 네트워크 조회면 `live`, `--metadata-file` fixture를 쓴 재현
테스트면 `offline`입니다. 콘솔과 workflow 알림에도 같은 값을 표시하므로 fixture의 가상
버전이 실제 배포 후보처럼 보이지 않습니다.

이 감시는 모바일 API를 호출하거나 사용자 토큰을 수집하지 않습니다. 앱 버전이 바뀌었다는
사실만 다음 정적 감사의 트리거로 사용합니다.

## 공식 API 변경의 정기 분석 (Claude Code)

`Daily Monitor`는 GitHub-hosted runner에서 공식 REST/AsyncAPI 스펙을 결정적으로 수집하고
변경분을 보호된 자동화 PR로 기록합니다. 의미 해석은 공개 저장소에 self-hosted runner를 연결하지 않고,
소유자 Mac의 [`tools/api_change_analysis.sh`](../tools/api_change_analysis.sh)가 Claude Code로 수행합니다.
로컬 claude.ai 로그인을 재사용하므로 별도 API 키나 GitHub secret이 없습니다.

```bash
tools/api_change_analysis.sh --check  # 미분석 spec 변경 목록만 확인
tools/api_change_analysis.sh          # 미분석 변경마다 분석 파일과 PR 생성(한 번에 최대 3건)
```

- **미분석 판정**: 분석 파일에 그 스펙 커밋 해시가 적혀 있으면 분석된 것입니다. 최신 스냅샷부터
  거슬러 올라가 처음 분석된 커밋을 만날 때까지가 모두 대기 대상이고, 오래된 것부터 처리합니다.
  (예전에는 최신 커밋 하나만 봐서, 두 실행 사이에 변경이 둘 쌓이면 앞의 것이 영영 빠졌습니다.)
- **격리(읽기 전용 모델)**: 차분(`tools/openapi_diff.py`, AsyncAPI `git show`)은 스크립트가 먼저 만들어
  checkout 밖의 파일로 넘깁니다. 모델은 `claude -p --safe-mode --strict-mcp-config --permission-mode dontAsk`로
  `Read`·`Grep`·`Glob`만, 그것도 checkout 과 입력 폴더 경로로 한정해 씁니다(쓰기·Bash·웹 금지). 경로 없는
  `Read` 는 `--safe-mode` 에서도 디스크 전체를 읽을 수 있음을 2026-11-07 실측으로 확인했습니다 — 보고서가 공개 PR
  본문이 되므로 홈 폴더의 키·세션 파일을 읽지 못하게 막습니다. 보고서는 출력으로만 돌려주고, 공개 전에 비밀값
  모양의 문자열(`tssk_live_…`, GitHub·AWS·Slack 토큰, 개인 키)이 있으면 중단합니다. 스펙 문구에 지시가 섞여도
  저장소·도구·`.git`(훅·설정)을 바꿀 수 없습니다. 파일 쓰기·커밋·PR은 스크립트가 하고, 제목·커밋 해시가
  없거나 checkout이 바뀌었으면 중단합니다. 공개 PR의 코드는 개인 Mac에서 실행하지 않습니다.
- **스케줄**: macOS `launchd`(`~/Library/LaunchAgents/com.tossctl.api-analysis.plist`)가 매일 07:20·19:20 KST에
  `origin/main` 의 스크립트를 실행합니다(로컬 checkout 이 어느 브랜치에 있든 같은 버전). 실패하면 macOS 알림이 뜹니다. GitHub 모니터의 07:00·19:00 KST 수집 뒤 20분 여유를 둔 값입니다. Mac이 잠들어 있던 동안
  놓친 실행은 깨어날 때 한 번 돕니다. 로그: `~/Library/Logs/tossctl-api-analysis.log`.
- 2026-11 Codex 구독 해지로 Codex CLI(`codex exec`)에서 Claude Code로 옮겼습니다.

## 무인 자동 개발 (Orca)

감지된 변동을 사람 없이 대응·배포하는 파이프라인입니다. 절차와 규칙은
[`docs/automation/auto-dev.md`](automation/auto-dev.md)가 유일한 지시서입니다.

- **큐**: GitHub 이슈 라벨 `auto-dev`. 위 분석이 `feature-candidate`/`breaking-risk` 면
  `tools/api_change_analysis.sh` 가, WTS 카탈로그에서 코드가 쓰는 경로가 사라지면
  `tools/auto_dev_precheck.py` 가 만듭니다.
- **실행**: Orca 자동화 `tossctl 자동 개발`(Claude, 실행마다 `origin/main` 새 worktree)이 매시간
  사전 검사(`tools/auto_dev_precheck.py`, `origin/main` 버전)를 돌려 할 일이 있을 때만 시작합니다.
- **안전장치**: `auto-dev/*` PR 은 `Auto-dev Guard`(`pull_request_target` — 기준 브랜치의 정의로 실행돼 PR 이
  고칠 수 없음)가 main 의 `tools/auto_dev_guard.sh` 로 보호 경로(주문·거래 쓰기, CI·릴리즈, 설치·셀프업데이트,
  인증 헬퍼, 의존성, 자동화 자신) 변경을 검사해, 위반이면 PR 을 닫아 머지를 막습니다(이름 변경도 양쪽 경로로
  검사). CI 의 같은 단계는 이중 방어입니다. 멈춘 이슈는
  `ready-for-human` 라벨과 macOS 알림으로 넘어옵니다. 배포는 하루 1회까지, `verify-live` 가 초록이어야 끝입니다.

## API 회귀 감시 (`tossctl monitor api`)

토스 웹 API는 예고 없이 변경됩니다. 과거 두 차례 user-facing 회귀가 있었습니다:

- [#15 / #17](https://github.com/JungHoonGhae/tossinvest-cli/issues/15) — User-Agent 핑거프린팅 차단 (v0.3.6 fix)
- [#29](https://github.com/JungHoonGhae/tossinvest-cli/issues/29) — `/sections/all` body 계약 변경 (v0.4.8 fix)

`monitor api` 명령은 95개 read-only endpoint 를 schema-invariant probe 로 호출해 이런 변경을 사용자보다 먼저 감지합니다.

`experimental.paper_trading=true`로 옵트인한 경우에는 모의 잔고·교육 요약·대기 주문·완료
주문 4개를 추가해 총 99개를 검사합니다. 옵트인하지 않은 사용자의 일반 회귀 신호와 아직
롤아웃 중인 기능의 신호가 섞이지 않도록 기본 목록에서는 제외합니다.

### 동작 흐름

```
[당신 머신: tossctl monitor api]
       ↓ (당신 세션 쿠키)
[토스 서버] ← 본인 계좌 조회
       ↓ (응답)
[당신 머신: 응답 schema 체크]
       ↓ (실패 시만)
[당신이 설정한 Discord webhook] → 당신 채널
```

`monitor api` 는 본인 머신에서만 실행되며, 본인 세션으로 본인 계좌만 조회합니다. webhook URL 은 코드에 기본값이 없어 사용자가 직접 설정합니다.

### Probe 목록

런타임 목록인 `internal/monitor.Probes()` 가 단일 진실 소스입니다. 92개는
`internal/ops` 레지스트리의 오퍼레이션 옆 `ProbeSpec` 또는 공용 probe에서 파생되고,
카탈로그 오퍼레이션이 없는 CLI 전용 3개만 `internal/monitor/probes.go` 에 직접 선언됩니다.

| 보호 영역 | Probe (개수) |
| --- | --- |
| 계좌·포트폴리오 | `account-list`, `account-summary-overview`, `account-all-overview`, `account-receivable`, `account-interest-years`, `account-commission-info`, `account-last-login`, `account-margin-frozen`, `account-accident-count`, `portfolio-positions`, `portfolio-folders`, `hidden-holdings`, `trading-simple-trade`, `trading-exchange-choice`, `trading-ats-notification`, `option-real-time-tick`, `securities-transfer-my-accounts`, `securities-transfer-recent-accounts`, `asset-performance-all`, `asset-performance-account`, `asset-snapshots-all`, `asset-snapshots-account`, `asset-snapshot-detail-all`, `asset-snapshot-detail-account` (24) |
| 주문·자금 | `pending-orders`, `completed-orders-all-dates`, `order-funding`, `auto-trades`, `transactions-kr`, `transactions-us` (6) |
| 시세·종목 | `quote-product-prices`, `quote-stock-infos`, `quote-trades`, `quote-orderbook`, `quote-price-limits`, `quote-chart`, `quote-charts`, `quote-reasons`, `quote-crypto`, `quote-stock-signals`, `stock-search`, `trading-flows`, `option-expiries`, `quote-stock-news`, `quote-stock-filings`, `quote-target-price` (16) |
| 시장·리서치 | `market-index`, `index-prices`, `index-info`, `stock-ranking`, `investor-rankings`, `theme-rankings`, `sectors-tics`, `sector-detail-simple`, `sector-detail-overview`, `sector-detail-stocks`, `sector-detail-etfs`, `sector-detail-news`, `ai-signals`, `ai-signal-detail`, `screener-presets`, `screener-filter-range`, `earning-call`, `earning-call-home`, `earning-call-detail`, `earning-call-transcript`, `earning-call-report`, `ai-index-detail`, `news-briefing`, `market-news-briefing`, `holdings-news`, `market-issues`, `market-calendar`, `market-key-events`, `market-halt`, `market-trading-hours` (30) |
| 개인화·계좌 부가기능 | `community-rankings`, `lending-expected`, `lending-top-revenue`, `accumulation-plans`, `profit-overview`, `ria-report`, `open-banking-status`, `open-banking-creatable`, `open-banking-registration`, `auto-trading-open-banking`, `notification-settings`, `notification-inbox-unread`, `notification-reasoning-agreement`, `notification-reasoning-news-count`, `price-alerts`, `watchlist`, `watchlist-groups`, `watchlist-group`, `watchlist-news` (19) |
| 모의투자(옵트인) | `paper-cash-balance`, `paper-education-summary`, `paper-pending-orders`, `paper-completed-orders` (4) |

이름·method·endpoint 전체 매핑은 [`AGENTS.md`](../AGENTS.md) 의 “Probe 목록”에 있고,
다음 명령으로 실제 런타임 구성을 검증할 수 있습니다.

```bash
go run ./tools/wtsinventory -mode probes -root "$(pwd)" | jq 'length'
# 95
```

위 inventory 명령은 사용자 설정과 무관한 안정 표면 95개를 출력합니다. 실제
`tossctl monitor api`는 옵트인 설정을 읽어 paper probe 4개를 더 실행합니다. WTS 주간 정적 모니터는 별도로
`rolling_features.paper-trading-us-options`의 UI flag·활성 build·critical endpoint와 stable
승격 기준 변경을 감시합니다. 현재 `/paper/init`의 불투명한 500이 해결되지 않아 승격 심사는
`blocked`입니다.

각 probe 는 status 200 + 핵심 JSON 경로 존재 + 타입을 검사합니다. Toss 가 새 필드를 추가하는 변경은 통과시키고, 핵심 필드가 사라지거나 빈 응답을 받으면 실패합니다.

계좌·관심종목 폴더에 의존하는 probe는 선행 조회를 검증한 뒤 실행합니다. 폴더 조회가
정상이고 목록이 비었을 때만 `skipped`로 표시합니다. 선행 조회 실패·응답 손상·probe 누락은
`blocked by account-list` 또는 `blocked by watchlist-groups`로 실패 처리하고, 선행 probe의
원래 상태 코드도 남깁니다. `--quiet`에서도 이 실패 사유를 출력합니다. 선행 조회에 의존하지
않는 probe는 계속 검사합니다.

### 응답 모양 비교 (`--save-baseline`)

위 검사는 probe 마다 핵심 경로만 봅니다. 나머지 필드가 사라지거나 비면 status 200 인 채로 CLI 에
빈 값이나 0 이 나올 수 있습니다. 결과가 정상일 때 기준을 한 번 저장해 두면 이후의 `monitor api` 가
같은 응답을 기준과도 비교합니다. 요청은 늘지 않습니다.

```bash
tossctl monitor api --save-baseline   # 지금 모양을 정상 기준으로 저장
tossctl monitor api                   # 이후 실행은 자동으로 비교
tossctl monitor api --output json     # 조회·필드별 변화를 JSON 으로
```

| 변화 | JSON `change` | 판정 | exit |
| --- | --- | --- | --- |
| 있던 필드가 사라짐 | `missing` | 바뀜(`changed`) | 1 |
| 값의 종류가 바뀜 | `type_changed` | 바뀜(`changed`) | 1 |
| 늘 null 이던 필드가 사라짐 | `missing` | 확인 필요(`review`) | 0 |
| 목록의 일부 항목에서만 사라짐 | `missing_in_some` | 확인 필요(`review`) | 0 |
| 채워지던 필드가 null | `null` | 확인 필요(`review`) | 0 |
| 채워지던 문자열·목록·객체가 빔 | `empty` | 확인 필요(`review`) | 0 |
| 새 필드 | 없음 | 알리지 않음 | 0 |

- 보유 종목이 없거나 장이 닫혀도 목록과 필드는 빕니다. 그래서 빈 값은 고장으로 단정하지 않습니다.
  `--quiet` 은 확인 필요의 개수만 출력하므로, 알림만 쓴다면 가끔 `--quiet` 없이 실행하세요.
- 정상으로 확인한 차이는 `--save-baseline` 을 다시 실행해 받아들입니다. 기준은 바꿔치기가 아니라
  더하기라서, 장중과 장 마감 뒤에 한 번씩 저장하면 불필요한 알림이 줄어듭니다. 처음부터 다시 만들려면
  파일을 지우고 저장합니다.
- 실패한 probe 의 응답은 기준에 넣지 않습니다.
- 기준은 설정 폴더의 `api-shape-baseline.json`(`0600`)에 있습니다. 필드 이름과 종류만 있고 값은 없습니다.
  계좌번호·종목 코드·날짜처럼 데이터로 보이는 키가 하나라도 있는 객체는 키를 모두 `*` 로 합칩니다.
  영문 소문자 단어처럼 생긴 키는 필드 이름으로 봅니다.

**잡지 못하는 것**: 값이 틀린 것은 모릅니다. 종류가 맞으면 잘못된 가격이나 0 도 통과합니다. 기준을
저장할 때 이미 비어 있던 필드와 `*` 로 합친 객체에서 사라진 키, probe 가 없는 조회도 잡지 못합니다.

점검은 읽기 요청만 보냅니다. `internal/monitor/readonly.go` 의 허용 목록에 없는 요청(GET 이 아닌 요청 중
목록에 적힌 조회용 POST 를 뺀 전부, 토스증권 웹 API 가 아닌 주소)은 보내기 전에 막습니다.

### Cron + 알림 합성

`monitor api` 는 exit 0/1 만 반환합니다. 알림 채널은 cron 라인의 `||` 우항에서 사용자가 자유롭게 합성합니다. `crontab -e`:

```cron
# 매시간 정각, 실패 시 Discord 알림
0 * * * * /usr/local/bin/tossctl monitor api --quiet || \
  curl -sS -X POST -H 'Content-Type: application/json' \
    -d '{"content":"⚠️ tossctl regression"}' \
    'https://discord.com/api/webhooks/...'
```

Discord 외 Slack · ntfy · macOS notification · 이메일 등 다른 채널 합성 예시는 [`AGENTS.md`](../AGENTS.md). launchd · systemd timer 등 다른 스케줄러도 동일하게 동작합니다 (exit code 기반).

### 출력 예시

정상 (모든 probe 통과):

```
  ✓ market-index — status=200 (43ms)
  ✓ index-prices — status=200 (53ms)
  … remaining probes …

85 passed, 0 failed, 0 skipped
```

계정에 관심종목 폴더가 하나도 없으면 `watchlist-group` 상세 probe는 적용할 대상이 없어
`skipped`가 됩니다. 이는 정상 상태이며 exit code는 0입니다(예: `81 passed, 0 failed, 1 skipped`).

실패 (예: #29 같은 body-contract 회귀):

```
  ✗ portfolio-positions — status=200: result.sections is empty — likely body-contract regression (#29-class)
… 81 passing probes omitted …

81 passed, 1 failed, 0 skipped
```

webhook 페이로드:

```
🚨 tossctl API regression detected (0.4.9)
2026-05-13 10:00 UTC — 1/86 probes failed

❌ portfolio-positions — POST wts-cert-api.tossinvest.com/api/v2/dashboard/asset/sections/all
    status=200, result.sections is empty — likely body-contract regression (#29-class)
```

### 새 probe 추가

새 read-only endpoint 의존이 카탈로그 오퍼레이션에 연결되면 해당 `internal/ops`
항목에 `ProbeSpec` 을 같이 선언합니다. 여러 HTTP 요청을 합치는 오퍼레이션이면 첫
의존성은 `Probe`, 나머지는 `ExtraProbes`에 선언해 모든 요청 계약을 감시합니다.
오퍼레이션·probe 소유권이 한 곳에 남아 MCP, CLI, monitor 계약이 같이 바뀔 수 있습니다.
공용 의존성은 `ProbeRefs`로 이름을 참조해 실제 probe는 한 번만 실행합니다. 계좌 범위
요청은 `AccountScoped: true`로 표시하면 monitor가 먼저 검증한 `account-list` 응답에서
기본 계좌 키를 구해 `accountKey` 헤더로 넣습니다.

실행 회귀 테스트는 `internal/monitor/runner_test.go`에 있습니다. 실제 실행 경로에 로컬 HTTP
서버 또는 fixture transport를 연결해 선행 조회·인증 정보 전달·동시 실행 제한·취소를 검증하며,
실제 토스 세션은 사용하지 않습니다.

```go
Probe: &ProbeSpec{
    Name:   "new-endpoint", Method: "POST",
    URL:    probeCert + "/api/v2/...",
    Body:   `{"types":["..."]}`,
    Check: func(status int, body []byte) error {
        if err := ExpectStatus(status, 200); err != nil {
            return err
        }
        return ExpectPath(body, "result.someKey", "array")
    },
},
```

카탈로그 오퍼레이션이 없는 CLI 직접 표면은 예외적으로
`internal/monitor/probes.go` 에 넣습니다. 새 Check 함수는 schema 진단 메시지만 반환하면
됩니다. `ExpectStatus` / `ExpectPath` 가 기본 패턴입니다.
