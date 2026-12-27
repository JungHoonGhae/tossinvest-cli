# 익명 사용·오류 텔레메트리

> **지금은 아무것도 보내지 않습니다.** 배포판에 수집 주소가 들어 있지 않아 묻지도, 보내지도
> 않습니다. 이 문서는 클라이언트가 지키는 약속과, 수집을 시작하기 전에 정해야 할 일을 적습니다.

증권 계좌를 다루는 도구라서 신뢰가 기능보다 먼저입니다. 텔레메트리는 기본으로 꺼져 있고,
사용자가 직접 동의해야 켜집니다.

## 보내는 것

명령 한 번에 한 건, MCP에서는 카탈로그 오퍼레이션 한 번에 한 건입니다. 본문은 아래가 전부이며
[`schemas/telemetry.schema.json`](../schemas/telemetry.schema.json)이 기준입니다.

```json
{"schema":1,"version":"1.2.3","os":"darwin","arch":"arm64","surface":"cli","command":"quote get","backend":"wts","ok":false,"error":"http_5xx","http_status":503,"duration":"lt_3s"}
```

| 필드 | 값 |
|---|---|
| `schema` | 본문 형식 버전 |
| `version` | 정식 릴리즈 버전. 직접 빌드한 버전 문자열은 `other` |
| `os` · `arch` | `darwin`·`linux`·`windows`, `amd64`·`arm64`, 그 밖은 `other` |
| `surface` | `cli` 또는 `mcp` |
| `command` | 등록된 명령 경로나 오퍼레이션 ID. 없는 명령을 입력하면 입력값 대신 `unknown` |
| `backend` | `wts`·`openapi`·`local`. 자동 라우팅이라 하나로 정할 수 없으면 `auto` |
| `ok` | 성공 여부 |
| `error` | 실패했을 때만. 아래 분류 중 하나 |
| `http_status` | 실패한 응답의 상태 코드. 알 수 없으면 생략 |
| `duration` | 실행 시간 구간. `lt_100ms`·`lt_1s`·`lt_3s`·`lt_10s`·`lt_60s`·`ge_60s` |

오류 분류는 오류의 **타입**으로만 정하며 오류 문구는 읽지 않습니다.

| 분류 | 뜻 |
|---|---|
| `usage` | 없는 명령, 잘못된 플래그·인자 개수, 필수 플래그 누락 |
| `canceled` · `timeout` · `network` | 취소, 시간 초과, 연결 실패 |
| `no_session` · `auth_rejected` · `official_required` | 세션 없음, 인증 거절, 공식 키 필요 |
| `ip_not_allowed` · `account_ambiguous` · `rate_limited` | 허용되지 않은 IP, 계좌 미지정, 호출 제한 |
| `http_4xx` · `http_5xx` · `http_other` | 그 밖의 서버 응답 |
| `decode` | JSON 해석 실패. 대개 서버 응답 형식이 바뀐 신호 |
| `trading_gate` | 설정이나 `--execute`·`--confirm` 확인에서 막힘 |
| `broker_action_required` · `broker_rejected` · `order_unconfirmed` | 추가 확인 필요, 주문 준비 거절, 접수 결과 미확인 |
| `other` | 분류하지 못한 오류 |

`order` 명령도 동의했다면 명령 이름과 성공 여부가 포함됩니다. 종목·수량·가격은 포함되지 않습니다.

## 보내지 않는 것

- 인자와 플래그 값, 종목, 수량, 금액, 주문·계좌 번호, 이름·전화번호
- 토큰·쿠키, 파일 경로, 호스트·사용자 이름, 오류 문구, 서버 응답, 스택
- 사용자·기기·세션을 구분하는 ID, 기기 지문, 클라이언트 시각
- API 주소. 지금은 경로 틀도 보내지 않습니다

`Event` 구조체에 없는 필드는 보낼 방법이 없습니다. 전송 직전과 전송 프로세스가 본문을 각각
검증하고, 허용 목록 밖의 값이 하나라도 있으면 그 기록을 버립니다.

## 동의와 끄기

처음 한 번, 표 출력 명령이 성공적으로 끝난 뒤에만 묻습니다. 방금 실행한 명령이라면 어떤 본문이
나갈지 그 자리에서 보여 줍니다. Enter·Ctrl-C를 포함해 “예”가 아닌 답은 모두 거절로 저장하고
다시 묻지 않습니다. 동의하기 전에 끝난 명령은 동의해도 보내지 않습니다.

다음 경우에는 묻지 않습니다: 표준 입력·출력·오류 중 하나라도 터미널이 아님, `--output json|csv`,
CI, 주문·모의투자·MCP·ops·push·stream·monitor·update, 상태를 바꾸는 명령, 실패한 명령.

동의한 뒤에는 스크립트와 MCP에서 실행한 명령도 포함됩니다. 이 점은 동의 화면에도 적혀 있습니다.

```bash
tossctl telemetry status    # 상태와 이유
tossctl telemetry preview   # 본문 예시 출력, 전송하지 않음
tossctl telemetry on
tossctl telemetry off
TOSSCTL_TELEMETRY_PREVIEW=1 tossctl quote get 005930   # 이 명령의 실제 본문을 stderr 에 출력, 전송하지 않음
```

위에 있는 조건이 아래를 이깁니다.

1. 수집 주소가 없는 빌드 → 꺼짐
2. `DO_NOT_TRACK=1` → 꺼짐
3. `TOSSCTL_NO_TELEMETRY=1` → 꺼짐
4. `CI` 환경 변수 → 꺼짐
5. 저장된 선택. 없거나 읽을 수 없으면 꺼짐

선택은 설정 폴더의 `telemetry.json`에 저장합니다. 거래 권한이 든 `config.json`을 동의 때문에 다시
쓰지 않으려고 파일을 나눴습니다. 수집 항목이 늘면 `ConsentVersion`을 올립니다. 그러면 예전 동의는
무효가 되어 다시 물을 때까지 꺼지고, 예전 거절은 그대로 유지됩니다.

`--config-dir`를 읽기 전에 플래그 해석이 실패하면 어느 폴더의 선택을 따를지 알 수 없으므로 보내지
않습니다.

## 명령에 영향을 주지 않는 방법

- CLI는 명령의 일과 출력이 끝난 뒤 자식 프로세스에 본문을 넘기고 기다리지 않습니다. 수집 서버가
  멈춰도 주문을 포함한 모든 명령의 결과·종료 코드·stdout·stderr가 같습니다.
- 자식 프로세스에는 프록시·인증서 변수만 넘깁니다. API 키 같은 환경 변수는 넘기지 않습니다.
- MCP 서버는 백그라운드에서 보내며 동시에 4건을 넘으면 버립니다.
- 제한 시간은 2초이고, 재시도·로컬 대기열·리다이렉트 추적은 없습니다.
- 수집 주소는 빌드할 때만 정해집니다. 환경 변수나 설정으로 바꿀 수 없습니다.

## IP 주소

본문에는 IP가 없지만 HTTPS로 접속하는 이상 호스팅 업체는 IP를 봅니다. 수집부는 IP와
User-Agent를 읽거나 저장하지 않아야 합니다. Vercel에서 확인한 범위는 다음과 같습니다.

- 런타임 로그는 요청 경로와 User-Agent를 보여 주며, 보관 기간은 Hobby 1시간, Pro 1일,
  Enterprise 3일입니다. ([Runtime Logs](https://vercel.com/docs/logs/runtime)) Observability Plus를
  켜면 30일입니다. ([Observability Plus](https://vercel.com/docs/observability/observability-plus))
- 방화벽 트래픽 화면은 클라이언트 IP별로 묶어 볼 수 있습니다.
  ([Firewall Observability](https://vercel.com/docs/vercel-firewall/firewall-observability))
- Vercel은 고객 사이트 방문자의 IP와 IP에서 얻은 위치 정보를 수집한다고 밝힙니다. 보관 기간은
  “필요한 최소 기간”이라고만 적혀 있고 **구체적인 일수는 찾지 못했습니다.**
  ([Privacy Notice](https://vercel.com/legal/privacy-policy))

따라서 “IP가 어디에도 남지 않는다”고 안내하면 안 됩니다. 동의 화면도 호스팅 업체에는 보인다고
적습니다.

## 받는 쪽 비교 (2026-12-27 확인)

| | Vercel 웹사이트 API + Upstash Redis | PostHog Cloud EU | Sentry |
|---|---|---|---|
| 무료 범위 | Vercel 함수 월 100만 호출([Hobby](https://vercel.com/docs/plans/hobby)), Redis 월 50만 명령·250MB([요금](https://upstash.com/pricing/redis)) | 월 100만 이벤트, 카드 불필요([요금](https://posthog.com/pricing)) | 오류 월 5천 건, 사용자 1명([요금](https://sentry.io/pricing/)) |
| 보관 | 직접 정함(180일 제안) | 무료 1년, 종량제 2년([요금](https://posthog.com/pricing)) | 무료 30일, 유료 오류 90일([보관](https://docs.sentry.io/security-legal-pii/security/data-retention-periods/)) |
| 저장 지역 | Redis 지역 선택, 도쿄·싱가포르 있음([지역](https://upstash.com/docs/redis/features/globaldatabase)). 함수 기본은 미국 동부([지역](https://vercel.com/docs/functions/configuring-functions/region)) | 프랑크푸르트([저장](https://posthog.com/docs/privacy/data-storage)) | 미국 또는 프랑크푸르트. 일부 계정·사용량 정보는 미국([지역](https://docs.sentry.io/organization/data-storage-location/)) |
| IP | 저장소로 넘기지 않음. Vercel은 위 절과 같음 | EU는 기본으로 저장 안 함. 저장 전 GeoIP 변환은 따로 꺼야 함([IP](https://posthog.com/docs/privacy/data-collection#ip-data-capture)) | 저장 안 함 설정 가능. 켜도 위치 정보는 추출됨([스크러빙](https://docs.sentry.io/security-legal-pii/scrubbing/server-side-scrubbing/)) |
| 남용 방지 | 스키마 밖 요청 거절, 1KB 제한, WAF 속도 제한 1개 무료([WAF](https://vercel.com/docs/vercel-firewall/vercel-waf/rate-limiting)) | 공개 키로 누구나 임의 이벤트를 보낼 수 있고 우리 스키마로 거절하지 못함 | 공개 DSN. 구조가 같은 문제 |
| 식별자 | 없음 | `distinct_id` 필수([API](https://posthog.com/docs/api/capture)). 고정값으로 채워야 함 | 익명 집계보다 오류 원문·스택 분석용 |
| 유지 부담 | 수집 API와 보고 스크립트를 직접 관리 | 가장 적음. 대시보드 제공 | 적지만 사용량·실패율 집계에 맞지 않음 |

**추천: 기존 Vercel 웹사이트의 수집 API + Upstash Redis.** 허용 목록을 서버에서도 강제할 수 있고,
개별 기록 없이 날짜별 합계만 저장할 수 있으며, 사용자가 접속하는 업체가 이미 쓰는 Vercel로
한정됩니다. Redis REST API는 `fetch`로 부를 수 있어 새 npm 의존성도 없습니다.

운영 부담을 가장 줄이고 싶다면 PostHog EU가 차선입니다. 이때도 클라이언트가 PostHog로 직접 보내지
말고 수집 API가 검증한 뒤 넘겨야 합니다. Sentry는 정작 우리가 보내지 않기로 한 오류 원문과 스택이
있어야 쓸모가 커서 맞지 않습니다.

검토하고 뺀 Vercel 저장 방식:

- **Neon Postgres**: 쓰지 않으면 5분 뒤 멈추지만
  ([Scale to Zero](https://neon.com/docs/introduction/scale-to-zero)) 기록이 계속 들어오면 깨어
  있습니다. 최소 0.25 CU로도 한 달 약 180 CU-hour라 무료 100 CU-hour
  ([Plans](https://neon.com/docs/introduction/plans))를 넘을 수 있습니다.
- **Vercel Blob**: 새 업체가 필요 없지만 Hobby의 쓰기 작업이 월 2천 회입니다.
  ([요금](https://vercel.com/docs/vercel-blob/usage-and-pricing))
- **Web Analytics 사용자 정의 이벤트**: Pro 이상만 됩니다.
  ([요금](https://vercel.com/docs/analytics/limits-and-pricing))

### 저장 형식 제안

이벤트를 한 줄씩 쌓지 않고 합계만 저장합니다. 키는 `tossctl:telemetry:v1:<서버 날짜>`, 필드는
검증한 본문을 정해진 순서로 이은 문자열, 값은 건수입니다. `HINCRBY`와 `EXPIRE`로 이벤트 하나에 명령
두 개를 쓰므로 무료 범위에서 월 약 25만 건을 받을 수 있습니다. 시각은 날짜까지만 남깁니다.

수집부가 지켜야 할 것:

1. `POST`와 `application/json`만 받고 1KB를 넘으면 읽지 않고 413을 보냅니다.
2. `telemetry.schema.json`으로 검증하고, 명령 이름은 등록된 목록과도 비교합니다. 형식만 보면
   아무 단어나 넣어 필드 수를 늘릴 수 있습니다.
3. 본문·IP·User-Agent·헤더를 로그에 남기지 않고, 성공·거절 모두 본문 없이 응답합니다.
4. 저장에 실패해도 재시도를 요구하지 않습니다.

## 주인이 할 일

추천안은 Upstash 자원을 새로 만들어야 하므로 수집부를 이 저장소에 아직 넣지 않았습니다.

1. 위 추천안과 보관 기간(180일 제안), 개인정보 안내 방식을 정합니다.
2. Vercel 대시보드 → Storage → Marketplace에서 Upstash Redis를 `tossinvest-cli` 프로젝트에
   연결합니다. 약관을 직접 확인하고 무료 요금제와 가까운 지역을 고릅니다. 프로젝트의 Vercel
   요금제도 확인합니다. 로그 보관 기간과 WAF 비용이 달라집니다.
3. 수집 API `website-fumadocs/app/api/telemetry/route.ts`를 별도 PR로 만들고 위 네 조건을
   테스트합니다.
4. Vercel Firewall에 `/api/telemetry` 속도 제한 규칙을 추가합니다. 이 규칙은 IP로 횟수를 셉니다.
5. 이 문서와 웹사이트의 “지금은 보내지 않습니다” 문구를 실제 수집처·보관 기간·문의처로 바꿉니다.
6. GitHub Actions 변수 `TELEMETRY_ENDPOINT`를 만들고 `release.yml`의 `-ldflags`에 아래를 더합니다.
   주소는 비밀이 아닙니다. 지우고 다시 릴리즈하면 새 버전은 다시 묻지도 보내지도 않습니다.

   ```text
   -X github.com/JungHoonGhae/tossinvest-cli/internal/telemetry.Endpoint=${TELEMETRY_ENDPOINT}
   ```

7. 릴리즈 전에 그 빌드로 동의 → 한 건 전송 → 저장된 합계 → `telemetry off`를 직접 확인합니다.

수집을 멈춰야 하면 수집 API가 저장 없이 204를 보내게 하면 됩니다. 이미 배포된 버전도 영향을 받지
않습니다.

## 결과를 보는 방법

날짜별 해시를 읽어 합치는 읽기 전용 스크립트 하나면 충분합니다. 매주 다음 세 표를 만듭니다.

| 질문 | 계산 |
|---|---|
| 오류가 많은 명령 | `surface`·`command`별 실패 건수와 실패율. 30건 미만은 비율을 표시하지 않음 |
| 버전별 실패율 | `version`별 실패 ÷ 전체. 직전 버전보다 2배 이상이면 확인 |
| 오류 분류 추이 | 날짜 × `error` 건수. `decode`·`http_4xx`가 갑자기 늘면 API 변경을 의심하고 `monitor api`와 대조 |

실패율에서는 `usage`·`canceled`·`trading_gate`를 뺍니다. 도구 고장이 아니라 입력이나 안전장치가
동작한 결과입니다. 이 숫자는 **동의한 사용자의 실행 횟수**이고 사용자 수나 전체 사용자의 비율이
아닙니다. 자동화 한 곳이 숫자를 키울 수도 있고, 공개된 주소라 가짜 요청도 섞일 수 있습니다.

### 사용자 수가 필요하다면

지금은 집계하지 않습니다. 필요하면 다음 중에서 정하고 `ConsentVersion`을 올립니다.

1. **집계하지 않음(현재)**: GitHub 릴리즈 다운로드 수로 추세만 봅니다.
2. **하루 첫 실행 표시**: 식별자 없이 `first_today: true`만 더합니다. 날짜별 활성 설치 수를 어림할
   수 있고 날짜 사이는 연결되지 않습니다. 필요하다면 이 방법을 추천합니다.
3. **주기적으로 바뀌는 임의 ID**: 재방문을 볼 수 있지만 같은 기간의 기록이 한 기기로 묶입니다.

## 개인정보보호법 관점에서 확인할 점

법률 판단이 아니라 수집을 시작하기 전에 확인할 목록입니다. 조문은 2026-09-11 시행
[개인정보 보호법](https://www.law.go.kr/LSW/lsInfoR.do?ancYnChk=0&efYd=20260911&lsiSeq=283839)을
기준으로 했습니다.

- **개인정보에 해당하는가**: 제2조제1호나목은 다른 정보와 쉽게 결합해 알아볼 수 있는 정보도
  개인정보로 봅니다. 제58조의2는 시간·비용·기술을 합리적으로 고려할 때 더 이상 개인을 알아볼 수
  없는 정보를 적용에서 제외합니다. 본문만 볼 때와, 접속 중 처리되는 IP까지 함께 볼 때를 나누어
  확인해야 합니다.
- **동의를 받을 때 알릴 사항**: 해당한다면 제15조제2항의 고지 사항(목적·항목·보유 기간·거부할 권리
  등)이 동의 화면과 이 문서에 모두 있는지 확인합니다. 보유 기간은 아직 정하지 않았습니다.
- **처리방침·위탁·파기**: 제30조, 제26조, 제21조에 따른 공개·위탁 계약·파기가 필요한지 확인합니다.
- **국외 이전**: Vercel과 Upstash는 국외에서 처리할 수 있습니다. 제28조의8과 개인정보보호위원회의
  [국외이전 안내](https://pipc.go.kr/np/default/page.do?mCode=D060040010)를 확인합니다. 안내는
  국외 업체가 정보주체에게서 직접 수집하는 경우와 국외 이전을 구분합니다.

판단이 필요하면 개인정보보호위원회나 전문가에게 문의합니다.
