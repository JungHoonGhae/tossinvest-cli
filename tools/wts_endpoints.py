#!/usr/bin/env python3
"""Track the Toss WTS web API surface and classify each endpoint.

Toss's web app has no public spec, so we extract every `/api/vN/...` path from
the production JS bundles and classify it:

  implemented — tossctl already exposes this (mapped to a command)
  excluded    — intentionally out of scope (onboarding/KYC/promo/telemetry/UI)
  candidate   — not yet implemented; a lead for a future tossctl feature

Run with no args to refresh docs/reverse-engineering/wts-endpoints.json and
print a summary + any endpoints added/removed since the committed catalog.
Exit code 0 reports a complete scan; collection failure or a suspicious mass
shrink exits nonzero without overwriting the existing catalog.

stdlib only (runs in CI without deps), except `brotli` — needed only because
the WTS CDN serves brotli regardless of Accept-Encoding (2026-11-07).
"""
import argparse
import concurrent.futures
import datetime
import gzip
import importlib.util
import io
import json
import os
import re
import subprocess
import sys
import threading
import urllib.error
import urllib.parse
import urllib.request

try:
    import evidence_bundle as _evidence_bundle
except ImportError:
    _eb_path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "evidence_bundle.py")
    _eb_spec = importlib.util.spec_from_file_location("evidence_bundle", _eb_path)
    _evidence_bundle = importlib.util.module_from_spec(_eb_spec)
    _eb_spec.loader.exec_module(_evidence_bundle)

BUILD_ID_RE = re.compile(r"^[A-Za-z0-9._-]{4,128}$")
ROLLING_BUILD_HISTORY_MAX = 10
_LAST_COLLECTION = None

BASE = "https://www.tossinvest.com"
# 모바일 앱 WebView 가 함께 로드하는 추가 프런트엔드(2026-11-15 발견). `.tossinvest.com`
# 세션과 `/assets/v2/_next` 청크 레이아웃을 www 와 공유하지만 라우트 집합이 더 크다 —
# 이들만 선언하는 엔드포인트도 같은 WTS 세션으로 호출된다(최초 측정 시 service 가
# www 에 없는 641 개를 더했다). BASE 와 함께 크롤해 한 카탈로그로 병합한다.
# 증권 섹션은 `im/toss/tosssecurities/webview` 가 service·mts 호스트를 로드한다.
MTS_BASE = "https://mts.tossinvest.com"
EXTRA_BASES = ["https://service.tossinvest.com", MTS_BASE]
UA = ("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 "
      "(KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36")
CATALOG = os.path.join("docs", "reverse-engineering", "wts-endpoints.json")
GO_WTS_SOURCE_ROOTS = (
    "internal/client",
    "internal/push",
    "internal/monitor",
    "internal/ops/wts_operations.go",
    "internal/ops/research_operations.go",
)
GO_FMT_VERB_RE = re.compile(
    r"%(?:\[[0-9]+\])?[-+#0 ']*[0-9]*(?:\.[0-9]+)?[vTtbcdoOqxXUeEfgGsxp]"
)

# Public bundle discovery normally observes only a handful of builds, roughly
# one hundred chunks, and a few hundred routes. These deliberately generous
# ceilings keep a malformed/noisy bundle from turning the weekly monitor into
# an unbounded crawler. Exceeding a ceiling fails before catalog overwrite.
DISCOVERY_MAX_BUILDS = 8
DISCOVERY_MAX_CHUNKS = 1000
DISCOVERY_MAX_ROUTES = 2000
DISCOVERY_MAX_DEAD_LAZY_CHUNKS = 10
# mts 는 모든 앱의 청크를 importmap 에 전부 적는다(2026-12-27 측정: 1,709개, 약 137MB).
DISCOVERY_MAX_MTS_CHUNKS = 3000
DISCOVERY_MAX_REDIRECTS = 5
DISCOVERY_MAX_RESPONSE_BYTES = 16 * 1024 * 1024
DISCOVERY_MAX_TOTAL_BYTES = 384 * 1024 * 1024

# Features in an upstream rollout need a second lifecycle axis beyond endpoint
# classification. A route can be implemented by tossctl while the upstream UI
# flag, call graph, or eligibility behavior is still changing between builds.
ROLLING_FEATURES = {
    "paper-trading-us-options": {
        "lifecycle": "rolling_out",
        "stability": "experimental",
        "bundle_markers": ["option.paper.wts.open"],
        "critical_endpoints": [
            "/api/v1/paper/cash-balance",
            "/api/v1/paper/education/summary",
            "/api/v1/paper/trading/orders/histories/all/pending",
            "/api/v2/paper/trading/my-orders/markets/us-opt/by-date/completed",
            "/api/v2/paper/trading/order/prepare",
            "/api/v2/paper/trading/order/create",
            "/api/v2/paper/trading/order/cancel/prepare/{date}/{orderNo}",
            "/api/v3/paper/trading/order/cancel/{date}/{orderNo}",
            "/api/v3/paper/trading/order/bulk-cancel/prepare",
            "/api/v3/paper/trading/order/bulk-cancel",
        ],
        "promotion_criteria": {
            "target": "stable",
            "minimum_consecutive_builds": 3,
            "minimum_consecutive_live_probe_passes": 7,
            "minimum_observation_days": 7,
            "requires_official_ui_general_availability": True,
            "requires_complete_critical_surface": True,
            "requires_no_unresolved_5xx": True,
            "requires_consistent_init_education_order_state": True,
        },
    },
}


class WTSFetchError(RuntimeError):
    def __init__(self, message, status=None):
        super().__init__(message)
        self.status = status


def _origin(url):
    parsed = urllib.parse.urlparse(url)
    scheme = parsed.scheme.lower()
    host = (parsed.hostname or "").lower()
    port = parsed.port
    if port is None:
        port = {"http": 80, "https": 443}.get(scheme)
    return scheme, host, port


BASE_ORIGIN = _origin(BASE)


class SameOriginRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        target = urllib.parse.urljoin(req.full_url, newurl)
        if _origin(target) != BASE_ORIGIN:
            fp.close()
            raise RuntimeError(
                f"refusing redirected WTS asset outside {BASE_ORIGIN}: {_origin(target)}"
            )
        return super().redirect_request(req, fp, code, msg, headers, target)

    def http_error_302(self, req, fp, code, msg, headers):
        # urllib's default handler drains the complete redirect response before
        # following it. Returning the response lets fetch() close it unread and
        # follow a bounded number of same-origin hops under its own budget.
        location = headers.get("Location") or headers.get("URI")
        if not isinstance(location, str) or not location:
            fp.close()
            raise RuntimeError("WTS redirect response is missing Location")
        target = urllib.parse.urljoin(req.full_url, location)
        if _origin(target) != BASE_ORIGIN:
            fp.close()
            raise RuntimeError(
                f"refusing redirected WTS asset outside {BASE_ORIGIN}: {_origin(target)}"
            )
        return fp

    http_error_301 = http_error_302
    http_error_303 = http_error_302
    http_error_307 = http_error_302
    http_error_308 = http_error_302


FETCH_OPENER = urllib.request.build_opener(SameOriginRedirectHandler())


class DiscoveryByteBudget:
    """Bound downloaded bytes plus decoded gzip bytes across the crawler."""

    def __init__(self, limit=DISCOVERY_MAX_TOTAL_BYTES):
        self.limit = limit
        self.used = 0
        self._lock = threading.Lock()

    def reserve(self, count):
        with self._lock:
            next_total = self.used + count
            self.used = next_total
            if next_total > self.limit:
                raise RuntimeError(
                    f"WTS discovery byte budget exceeded: {next_total}>{self.limit}"
                )

# Bundle declarations and existing clients can use different, live-verified
# hosts for the same read. Accept only the exact pairs below; every other host
# mismatch remains a CI failure, not a reason to guess another host.
KNOWN_HOST_ALIASES = {
    # 2026-09-28: launcher declarations coexist with INFO callers. Both hosts
    # returned non-empty stocks/ticsItems arrays; unrelated paths stay strict.
    "/api/v2/search/stocks": {"wts-api", "wts-info-api"},
    "/api/v1/tics/all": {"wts-api", "wts-info-api"},
    "/api/v1/earning-call/upcoming": {"wts-cert-api", "wts-info-api"},
    "/api/v1/earning-call/home": {"wts-cert-api", "wts-info-api"},
    "/api/v1/dashboard/wts/overview/ai-signals/personalized": {"wts-cert-api", "wts-info-api"},
    "/api/v1/community/top-rankings/INFLUENCER": {"wts-cert-api", "wts-info-api"},
    "/api/v1/lens/issues": {"wts-cert-api", "wts-info-api"},
    "/api/v4/calendar/monthly": {"wts-cert-api", "wts-info-api"},
    # 2026-12-31: declared on both; Toss's client routes news to INFO, which
    # answered. The wts-api side was not called.
    "/api/v2/news/companies/{id}": {"wts-api", "wts-info-api"},
}

# ── classification rules ──────────────────────────────────────────────────
# implemented: a path is "implemented" if it matches any of these (these mirror
# the endpoints internal/client/*.go actually calls).
IMPLEMENTED = [
    r"^/api/v1/account/list$",
    r"^/api/v1/dashboard/all-accounts$",                         # account overview (Android + live verified)
    r"^/api/v1/openapi/client$",                                  # openapi status / doctor
    r"^/api/v1/openapi/client/allowed-ips(?:/[^/]+)?$",            # openapi IP allowlist
    r"^/api/v2/open-api/(?:registration|reissue)/cert/(?:push|status|complete)$",  # openapi setup (issue/reissue)
    r"^/api/v1/account/frontend/terms/list$",                     # openapi setup (issuance terms)
    r"^/api/v1/autotrade/open-banking/(info/find|creatable|need-registration)$", # accumulation funding status
    r"^/api/v1/trading/open-banking/auto-trading$",              # automated-order funding registration
    r"^/api/v1/user/last-login-info$",                            # account access status
    r"^/api/v1/margin/cert/frozen-account$",                      # account-specific margin freeze
    r"^/api/v2/account/unlock/accident-account/count$",            # account-specific incident count
    r"^/api/v1/inbox-alimies/has-unread$",                        # inbox unread state
    r"^/api/v1/reasoning/agreement$",                             # reasoning agreement state
    r"^/api/v1/reasoning-news/count$",                            # deprecated global content count output
    r"^/api/v1/trading/settings/simple-trade$",                    # trading settings (read-only)
    r"^/api/v2/trading/settings/investor-exchange-choice-type$",   # KRX/NXT routing preference
    r"^/api/v1/users/settings/me/ats-notification$",               # ATS notification preference
    r"^/api/v1/member-subscriptions/get-option-real-time-tick$",   # option tick subscription flags
    r"^/api/v1/securities-transfer/(my-accounts|recent-accounts)$", # stock-transfer account choices
    # Asset-snapshot chart paths are dynamic in the bundle. Match the complete
    # normalized template only: the old extractor's truncated `/chart` shadow
    # is not a callable endpoint and must remain outside implemented coverage.
    r"^/api/v1/asset-snapshot/(?:all-accounts/)?chart/(?:\{range\}/\{stepUnit\}|ONE_MONTH/DAY)$",
    r"^/api/v1/asset-snapshot/(?:all-accounts/)?(?:page|detail-by-date)$",
    r"^/api/v1/calendar/ai-summary/key-events$",                   # current key events
    r"^/api/v1/user-alimies$",                                     # notification settings
    r"^/api/v2/index-infos/[^/]+$",                                 # index session/feed metadata
    r"^/api/v1/user-price-alimy/[^/]+$",                           # price alert list/create
    r"^/api/v1/user-price-alimy/[^/]+/[^/]+/[^/]+$",               # price alert delete
    r"^/api/v1/my-assets/hidden-stocks/(hide|show)$",               # hidden holding write
    r"^/api/v2/hidden-stocks$",                                     # hidden holding list
    r"^/api/v2/reasoning/personalized$",                           # enriched personalized briefing
    r"^/api/v1/interest/accounts/annual/history",       # account interest
    r"^/api/v1/ria-calculator/(report|limit|tax-savings/optimized)$",  # tax ria
    r"^/api/v1/usa-market/get-option-biz-day-by-overtime$",            # market option-hours
    # 2026-08-04~07 추가분. **여기에 등록해야 보존된다** — endpoints[].status 를 손으로
    # 고치면 다음 주간 모니터가 자동 분류로 덮어써 implemented 가 candidate 로 되돌아간다
    # (2026-08-10 에 11건이 그렇게 뒤집혔다).
    r"^/api/v1/crypto-prices$",                                        # quote crypto
    r"^/api/v2/reasoning/stocks",                                      # quote reasoning
    r"^/api/v1/dashboard/wts/overview/signals$",                       # quote signals
    r"^/api/v1/search-all/wts-auto-complete$",                         # search
    r"^/api/v1/margin/cert/notice/receivable$",                        # account receivable
    r"^/api/v1/option-(maturity-date|both-chain)/get-all$",            # quote options
    r"^/api/v1/screener/filters/(base|range)$",                        # market filters
    r"^/api/v1/tics/rankings$",                                        # market themes
    r"^/api/v2/trading/order/buy-control/required-deposit-amount$",    # order funding
    r"^/api/v1/boards/popular-follower$",                              # community boards
    r"^/api/v1/trade-purpose-verification/status$",                    # account detail (거래목적 심사)
    # v2 만 구현했다 — v1 은 미국옵션 티어를 늘 null 로 준다 (2026-08-04 라이브 확인).
    r"^/api/v2/trading/commission-info$",
    r"^/api/v4/dashboard/wts/overview/indicator$",                     # market halt · market anomalies
    r"^/api/v1/dashboard/wts/overview/ai-signals$",                     # quote reasons (batch)
    r"^/api/v1/prime/users/benefits/cumulative$",                       # account prime (누적)
    r"^/api/v1/dashboard/common/stocks/mini-chart$",                    # quote charts (batch)
    r"^/api/v\d+/my-assets/summaries/",
    r"^/api/v\d+/my-assets/transactions/",
    r"^/api/v1/product/stock-prices",
    r"^/api/v\d+/stock-prices/[^/]+/(ticks|upper-lower|quotes|details)",
    r"^/api/v3/stock-prices/details",
    r"^/api/v\d+/stock-infos/[^/]+$",
    r"^/api/v1/stock-infos/[^/]+/wts-badges",
    r"^/api/v1/stock-infos/trade/trend/trading-trend",
    r"^/api/v1/stock-detail/ui/[^/]+/common",
    r"^/api/v2/search/stocks",
    r"^/api/v1/c-chart/",
    r"^/api/v1/rankings/realtime/stock",
    r"^/api/v1/new-watchlists$",
    r"^/api/v1/new-watchlists/groups$",
    r"^/api/v1/new-watchlists/groups/simple$",
    r"^/api/v1/new-watchlists/groups/\{(?:id|param)\}$",
    r"^/api/v1/new-watchlists/items(?:/remove)?$",
    r"^/api/v2/screener/",
    r"^/api/v1/dashboard/wts/overview/(exchange-rates|indicator/index)",
    r"^/api/v1/dashboard/common/cached-orderable-amount",
    r"^/api/v1/lending/revenue/account/expected$",
    r"^/api/v1/lending/revenue/account/top-revenue$",
    r"^/api/v2/dashboard/asset/sections",
    # 정확히 부르는 것만 건다. 접두사로 두면 부르지도 않는 형제 경로까지
    # implemented 가 된다 — `/usd/base-exchange-rate/{date}`(응답 스키마가 다른
    # 별개 API)와 `current-quote`·`/for-sell` 이 그렇게 잘못 표시돼 있었다.
    r"^/api/v1/exchange/current-quote/for-buy$",
    r"^/api/v1/exchange/usd/base-exchange-rate$",
    # A new version or sibling is a separate contract, not automatic support.
    # ListCompletedOrdersRange only calls the v2 date-range KR/US endpoint.
    r"^/api/v2/trading/my-orders/markets/(?:kr|us|\{(?:market|param)\})/by-date/completed$",
    r"^/api/v3/trading/my-orders/completed$",
    r"^/api/v1/trading/orders/calculate/[^/]+/(orderable-quantity|cost-basis-elements|average-price)",
    r"^/api/v2/trading/orders/calculate/[^/]+/cost-basis-elements",
    r"^/api/v1/trading/orders/histories/all/pending$",
    # Paper options use a physically separate ledger and dedicated routes. The
    # feature remains lifecycle=rolling_out even though these concrete calls
    # are implemented and live-verified; rollout stability is tracked below.
    r"^/api/v1/paper/(?:init|cash-balance|deposit|education/summary)$",
    r"^/api/v1/paper/trading/orders/histories/all/pending$",
    r"^/api/v2/paper/trading/my-orders/markets/us-opt/by-date/completed$",
    r"^/api/v2/paper/trading/order/(?:prepare|create)$",
    r"^/api/v2/paper/trading/order/cancel/prepare/\{[^}]+\}/\{[^}]+\}$",
    r"^/api/v3/paper/trading/order/cancel/\{[^}]+\}/\{[^}]+\}$",
    r"^/api/v3/paper/trading/order/bulk-cancel(?:/prepare)?$",
    r"^/api/v2/wts/trading/order/(create|prepare|cancel|correct)",
    r"^/api/v3/wts/trading/order/cancel/[^/]+/[^/]+$",
    r"^/api/v3/trading/order/[^/]+/available-actions$",
    r"^/api/v1/trading/settings/toggle",
    r"^/api/v2/system/trading-hours",
    r"^/api/v1/session/expired-at",
    r"^/api/v1/wts-login-extend(?:/.*)?$",
    r"^/api/v2/reasoning-contents/interest",
    r"^/api/v1/dashboard/wts/overview/rankings/by-investors$",  # market investors
    r"^/api/v1/earning-call/upcoming$",                          # market earnings
    r"^/api/v1/earning-call/home$",                              # market earnings --major
    r"^/api/v1/earning-call/events/[^/]+/info$",                 # market earnings <event-id>
    r"^/api/v1/company-events/[^/]+/transcripts/paragraph-inferences$",
    r"^/api/v2/company-events/[^/]+/report$",
    r"^/api/v1/reasoning/indices/[^/]+/detail$",
    r"^/api/v1/new-watchlists/recommend/news$",
    r"^/api/v2/news/companies/[^/]+$",                          # quote news
    r"^/api/v1/stock-detail/companies/[^/]+/filings$",          # quote filings
    r"^/api/v2/stock-infos/consensus/[^/]+$",                   # quote target-price
    r"^/api/v1/community/top-rankings(?:/[^/]+)?$",              # community rankings
    r"^/api/v1/dashboard/wts/overview/ai-signals/personalized$", # market briefing
    r"^/api/v1/dashboard/wts/overview/ai-signals/latest$",       # market briefing --scope kr|us
    r"^/api/v1/dashboard/wts/overview/ai-signals/detail$",       # market signal <symbol>
    r"^/api/v1/dividends/accounts/annual/history",               # portfolio dividends
    r"^/api/v1/prime/users/(info|benefits)$",                    # account prime
    r"^/api/v1/tics/all$",                                        # market sectors
    r"^/api/v2/dashboard/wts/overview/tics/[^/]+/(simple|overview|stocks|etfs|news)$", # market sector
    r"^/api/v1/tics/rankings$",                                   # market themes
    r"^/api/v1/index-prices(?:/[^/]+)?$",                          # market index <code> (지수 상세)
    r"^/api/v2/autotrade/plan/find$",                             # accumulate list
    r"^/api/v1/growth/autotrade/plan/stock(?:/[^/]+)?$",          # accumulate status
    r"^/api/v1/profit/overview$",                                 # profit
    r"^/api/v3/profit/readable-tab$",                             # profit (tab meta)
    r"^/api/v1/dashboard/wts/news$",                             # market news
    r"^/api/v1/lens/issues$",                                    # market issues
    r"^/api/v3/trading/auto-trading/histories$",                  # order autotrade
    r"^/api/v4/calendar/monthly(?:/[^/]+)?$",                     # market calendar
    r"^/api/v1/nova-calendar/ai/summary/weekly$",                 # market calendar (AI 요약)
    r"^/api/v1/account/detail$",                                  # account detail
    r"^/api/v1/transfer/withdrawable-status$",                    # account detail
    r"^/api/v1/dashboard/wts/overview/margin$",                   # account detail
    r"^/api/v1/margin/cert/differential-margin/enabled$",         # account detail
    r"^/api/v1/trade-purpose-verification/transfer-limit-restricted$",  # account detail
    r"^/api/v1/rights/us/dividend-option/account-give-type$",     # account detail (US dividend option)
    r"^/api/v1/profit/type/overview$",                            # profit summary
    r"^/api/v1/profit/wts/daily/market$",                         # profit daily
    r"^/api/v1/my-assets/transfer-income/overseas$",              # tax overseas
    r"^/api/v1/wts-notification$",                                # push SSE stream
]

# recommended: candidates worth implementing next (data/discovery features that
# fit tossctl's read surface). Tagged priority="next" so the catalog/monitor can
# surface "good to add next" separately from the long tail of candidates.
RECOMMENDED = [
    (r"^/api/v1/dividends/", "배당 내역/캘린더"),
    (r"^/api/v1/earning-call/", "실적발표(어닝콜) 일정"),
    (r"^/api/v1/crypto-prices", "가상자산 시세"),
    (r"^/api/v\d+/dashboard/wts/overview/ai-signals", "AI 시그널 확장"),
    (r"^/api/v\d+/dashboard/wts/overview/rankings/by-investors", "투자자별 랭킹(수급 discovery)"),
    (r"^/api/v1/companies/tics/rankings", "업종(TICS) 랭킹"),
    (r"^/api/v\d+/dashboard/wts/overview/tics", "업종(TICS) 개요·랭킹"),
    (r"^/api/v1/community/top-rankings", "커뮤니티 랭킹(인플루언서/수익률)"),
    (r"^/api/v1/r-chart", "실시간 차트"),
    (r"^/api/v\d+/prime/users/(benefits|info)", "토스프라임 혜택·구독 상태"),
    (r"^/api/v\d+/lending/revenue", "대주(주식대여) 수익"),
]

# excluded: out of scope. (pattern, reason)
EXCLUDED = [
    (r"^/api/v\d+/(?:ai-issue/sns-release/alimy|fomc-live/alimy|reasoning-contents/alimy/subscription)$",
     "redundant notification preference read (/user-alimies is canonical)"),
    (r"^/api/v\d+/dashboard/intelligences/all$", "home UI polling/composition placeholder"),
    (r"^/api/v\d+/(account-open|multi-account-open)", "account opening flow"),
    (r"^/api/v\d+/account/additional-account-open", "account opening flow"),
    (r"^/api/v\d+/account/frontend/(terms|product-eligibility|opening|pension|ria|minor|mip|contracts|test|is-test)", "onboarding/eligibility UI"),
    (r"^/api/v\d+/account/(fatca|investment-propensity|report|product-detail|locked-status|change-account|detail)", "account admin / tax / KYC"),
    # 권리 행사(exercises) = 배당 수령 방식 변경 같은 계좌 설정 쓰기. 라이브에서
    # POST 403 이고, `account detail` 이 계좌 변경 동작을 노출하지 않는 것과 같은
    # 기준으로 제외한다. 조회 쪽(dividend-option/account-give-type)만 구현.
    (r"^/api/v\d+/rights/[^/]+/exercises/", "account-setting write (권리 행사)"),
    (r"^/api/v\d+/kyc", "KYC"),
    # 단수 `account/` 만 걸러내고 있었다 — 토스는 같은 성격의 KYC·계좌관리 API 를
    # **복수** `accounts/` 에도 둔다. 2026-08-24 스윕에서 40여건이 그대로 candidate 로
    # 새어 백로그를 부풀리고 있었다.
    (r"^/api/v\d+/accounts/(fatca|investment-propensity|contracts|closeable|password|differential-margin|detail|auto-trade/(auth|event))", "account admin / KYC"),
    (r"^/api/v\d+/accounts/(?:ssn-verification|close)(?:/|$)", "sensitive account administration"),
    (r"^/api/v\d+/multi-account", "multi-account opening/terms"),
    (r"^/api/v\d+/open-banking", "open-banking linkage"),
    (r"^/api/v\d+/risk-taker", "quiz/marketing"),
    (r"^/api/v\d+/giphy", "GIF search (community composer)"),
    (r"^/api/v\d+/dashboard/common/ongoing-events", "events/promotion"),
    (r"^/api/v\d+/community/terms-agreement", "legal terms"),
    (r"^/api/v\d+/promotion", "marketing/promotion"),
    (r"^/api/v\d+/minor", "minor-account flow"),
    (r"^/api/v\d+/pension", "pension account flow"),
    (r"^/api/v\d+/lending/(?!revenue)", "stock lending product"),
    (r"^/api/v\d+/(auto-transfer|transfer-income|rename-documents)", "transfer/document admin"),
    # 토스 계좌 간 주식 이동(사내 대체) 흐름. 1원 인증·계좌 검증·draft/continue 가 섞인 자산 이동
    # 절차라 계좌관리 "변경" 과 같은 기준으로 제외한다. 2026-10-12 번들엔 descriptor 만 있고 웹 소비 코드가 없다.
    (r"^/api/v\d+/stockinout/intra-firm/", "intra-firm stock transfer flow (asset movement)"),
    (r"^/api/v\d+/foreign-(?:transfer|currency-account)/", "foreign-currency transfer/account flow (asset movement)"),
    (r"^/api/v\d+/terms", "legal terms"),
    (r"^/api/v\d+/portal/agreement-modules", "legal terms UI"),
    (r"^/api/v\d+/login", "login flow (handled by auth-helper)"),
    (r"^/api/v\d+/session/refresh$", "auth/session plumbing"),
    (r"^/api/v\d+/common/auth/", "auth/KYC plumbing (handled by auth-helper)"),
    (r"^/api/v\d+/settings/password/", "account security flow"),
    (r"^/api/v\d+/tuba", "telemetry/AB"),
    (r"^/api/v\d+/nova-feedback/", "product feedback UI"),
    (r"^/api/v\d+/(user-profiles|personalize|settings|user-setting)", "UI personalization/prefs"),
    (r"^/api/v\d+/(memo|forum|comments|feed)", "community/UGC"),
    (r"^/api/v\d+/product-eligibility", "product eligibility gating"),
    (r"^/api/v\d+/(perf-log|log)/", "telemetry"),
    (r"^/api/v\d+/wts-login-device", "device registration"),
]


def _read_asset_bytes(stream, path, budget):
    chunks = []
    response_bytes = 0
    while True:
        piece = stream.read(64 * 1024)
        if not piece:
            break
        response_bytes += len(piece)
        if budget is not None:
            budget.reserve(len(piece))
        if response_bytes > DISCOVERY_MAX_RESPONSE_BYTES:
            raise RuntimeError(
                f"WTS asset exceeds {DISCOVERY_MAX_RESPONSE_BYTES} byte limit: {path}"
            )
        chunks.append(piece)
    return b"".join(chunks)


class _BrotliReader:
    """File-like view over a brotli body that never expands more than one
    read() at a time, so _read_asset_bytes bounds it exactly like gzip."""

    def __init__(self, payload):
        try:
            import brotli
        except ImportError as exc:
            raise RuntimeError(
                "WTS serves brotli-compressed assets; install the decoder with "
                "`python3 -m pip install brotli==1.2.1`"
            ) from exc
        self._error = brotli.error
        self._decoder = brotli.Decompressor()
        self._pending = payload

    def read(self, size):
        if self._decoder.is_finished():
            return b""
        data = b""
        if self._pending is not None and self._decoder.can_accept_more_data():
            data, self._pending = self._pending, None
        try:
            out = self._decoder.process(data, output_buffer_limit=size)
        except self._error as exc:
            raise RuntimeError(f"invalid brotli WTS asset: {exc}") from exc
        if not out and self._pending is None and not self._decoder.is_finished() \
                and self._decoder.can_accept_more_data():
            raise RuntimeError("truncated brotli WTS asset")
        return out


def fetch(path, budget=None):
    # Route HTML and chunks occasionally return a transient empty/error response.
    # A single miss makes the route walk look like real endpoint deletion, so
    # retry each public asset before the inventory-level shrink guard decides.
    last_error = None
    for _ in range(3):
        try:
            current_url = BASE + path
            response = None
            for redirect_count in range(DISCOVERY_MAX_REDIRECTS + 1):
                req = urllib.request.Request(current_url, headers={
                    "User-Agent": UA, "Accept-Encoding": "gzip, identity",
                })
                response = FETCH_OPENER.open(req, timeout=25)
                status = response.getcode()
                if not isinstance(status, int) or not 300 <= status < 400:
                    break
                location = response.headers.get("Location") or response.headers.get("URI")
                response.close()
                if not isinstance(location, str) or not location:
                    raise RuntimeError("WTS redirect response is missing Location")
                target = urllib.parse.urljoin(current_url, location)
                if _origin(target) != BASE_ORIGIN:
                    raise RuntimeError(
                        f"refusing redirected WTS asset outside {BASE_ORIGIN}: {_origin(target)}"
                    )
                if redirect_count == DISCOVERY_MAX_REDIRECTS:
                    raise RuntimeError(
                        f"WTS asset exceeded {DISCOVERY_MAX_REDIRECTS} redirects: {path}"
                    )
                current_url = target
            if response is None:
                raise RuntimeError(f"failed to open WTS asset: {path}")
            try:
                final_url = response.geturl()
                if isinstance(final_url, str):
                    if _origin(final_url) != BASE_ORIGIN:
                        raise RuntimeError(
                            f"refusing redirected WTS asset outside {BASE_ORIGIN}: {_origin(final_url)}"
                        )
                encoding = response.headers.get("Content-Encoding", "").strip().lower()
                if encoding not in ("", "identity", "gzip", "br"):
                    raise RuntimeError(f"unsupported WTS Content-Encoding: {encoding}")
                payload = _read_asset_bytes(response, path, budget)
                if encoding == "gzip":
                    # urllib does not decompress even when the server sends gzip
                    # without negotiation. Bound both wire and expanded bodies;
                    # gzip.decompress would allocate the entire expansion first.
                    with gzip.GzipFile(fileobj=io.BytesIO(payload)) as decoded:
                        payload = _read_asset_bytes(decoded, path, budget)
                elif encoding == "br":
                    payload = _read_asset_bytes(_BrotliReader(payload), path, budget)
            finally:
                response.close()
            body = payload.decode("utf-8", "ignore")
            if body:
                return body
            last_error = RuntimeError("empty response")
        except urllib.error.HTTPError as exc:
            try:
                if exc.code == 404:
                    raise WTSFetchError(
                        f"failed to fetch required WTS asset {path} (HTTP 404)",
                        status=404,
                    ) from exc
                last_error = exc
            finally:
                exc.close()
        except RuntimeError:
            raise
        except Exception as exc:
            last_error = exc
    detail = "empty response"
    if isinstance(last_error, urllib.error.HTTPError):
        detail = f"HTTP {last_error.code}"
    elif last_error is not None:
        detail = type(last_error).__name__
    status = last_error.code if isinstance(last_error, urllib.error.HTTPError) else None
    raise WTSFetchError(
        f"failed to fetch required WTS asset {path} after 3 attempts ({detail})",
        status=status,
    ) from last_error


def fetch_route(path, budget=None):
    """Fetch a guessed UI route; a definitive 404 is absence, not truncation."""
    try:
        body = fetch(path, budget)
    except WTSFetchError as exc:
        if exc.status == 404:
            return None
        raise
    if not body:
        raise RuntimeError(f"failed to fetch required WTS route: {path}")
    return body


def require_fetched_assets(paths, bodies):
    """Abort inventory collection when a discovered asset could not be read."""
    missing = [path for path, body in zip(paths, bodies) if not body]
    if missing:
        preview = ", ".join(missing[:5])
        suffix = f" (+{len(missing) - 5} more)" if len(missing) > 5 else ""
        raise RuntimeError(f"failed to fetch required WTS assets: {preview}{suffix}")


# 앱 라우트별로 청크가 갈린다. `/` 와 `_buildManifest.js` 만 보면 **초기·공유 청크만**
# 잡히고, 지연 로딩되는 페이지 전용 청크는 통째로 안 보인다.
#
# 2026-08-03 에 이걸로 월간 증시 캘린더(`/api/v4/calendar/monthly/{month}`,
# `/api/v1/nova-calendar/ai/summary/weekly`)를 놓쳤다 — 카탈로그 949개 어디에도 없었고,
# `/calendar` HTML 을 받아보니 루트에 없는 청크가 10개 더 딸려 나왔다.
#
# 라우트 목록을 손으로 적으면 같은 실수가 규모만 줄어든 채 반복된다(처음 9개를 적었을
# 때 실제로는 43개를 더 놓치고 있었다). 그래서 **번들에서 라우트를 뽑아** 훑는다 —
# 토스가 화면을 추가하면 모니터가 알아서 따라간다.
#
# 각 라우트의 SSR HTML 에 그 라우트의 <script> 가 박혀 있으므로 브라우저 없이
# 순수 HTTP 로 수집된다(CI 에서 그대로 동작).

# Toss moves the asset prefix between deploys (/assets/v2 → /assets/v3 on
# 2026-11-07); never hard-code the version.
CHUNK_RE = r"/assets/v\d+/_next/static/chunks/[^\"']+\.js"
ASSET_BASE_RE = r"(/assets/v\d+)/_next/static/"
DEFAULT_ASSET_BASE = "/assets/v2"


def _asset_base(html, fallback=DEFAULT_ASSET_BASE):
    match = re.search(ASSET_BASE_RE, html or "")
    return match.group(1) if match else fallback

# webpack 런타임(`webpack-*.js`)의 지연 로딩 목록. 어떤 라우트 HTML 에도 안 나오는
# 청크가 여기에만 있다(2026-12-27 측정: service 183개, www 106개). 한 삼항식 안에 세
# 형태가 섞인다:
#   1. 9797===e?"static/chunks/9797-<hash>.js"
#   2. 42234===c?"static/chunks/"+c+"-<hash>.js"
#   3. "static/chunks/"+({<id>:"<name>"}[c]||c)+"."+{<id>:"<hash>"}[c]+".js"
# 워커 청크도 작은 런타임을 따로 싣는데, 3의 별칭이 `(7137===e?"<name>":e)` 이거나 2에서
# id 조건이 빠진다(자식이 하나뿐일 때). 후자의 id 는 `r.e(<id>)` 호출에서 읽는다.
_LAZY_PREFIX = '"static/chunks/'
_LAZY_LITERAL_RE = re.compile(r'"static/chunks/([^"]+\.js)"')
_LAZY_ID_SUFFIX_RE = re.compile(r'(?:(\d+)===\w+\?)?"static/chunks/"\+\w+\+"([^"]+\.js)"')
_LAZY_LOAD_RE = re.compile(r"\b\w+\.e\((\d+)\)")
_LAZY_HASH_MAP_RE = re.compile(
    r'"static/chunks/"\+(?:\(+\{([^{}]*)\}\)?\[\w+\]\|\|\w+\)'
    r'|\(((?:\d+===\w+\?"[^"]*":)+)\w+\)|\w+)'
    r'\+"\."\+\(?\{([^{}]+)\}\)?\[\w+\]\+"\.js"'
)
_LAZY_MAP_ENTRY_RE = re.compile(r'(\w+):"([^"]*)"')
_LAZY_TERNARY_ENTRY_RE = re.compile(r'(\d+)===\w+\?"([^"]*)"')


def lazy_chunks(path, body):
    """webpack 런타임이 선언한 지연 로딩 청크 경로. 목록이 없는 청크면 빈 집합."""
    names = set(_LAZY_LITERAL_RE.findall(body))
    recognized = len(_LAZY_LITERAL_RE.findall(body))
    for chunk_id, suffix in _LAZY_ID_SUFFIX_RE.findall(body):
        ids = [chunk_id] if chunk_id else _LAZY_LOAD_RE.findall(body)
        names.update(i + suffix for i in ids)
        recognized += bool(ids)
    for name_map, name_ternary, hash_map in _LAZY_HASH_MAP_RE.findall(body):
        aliases = dict(_LAZY_MAP_ENTRY_RE.findall(name_map)
                       + _LAZY_TERNARY_ENTRY_RE.findall(name_ternary))
        for chunk_id, digest in _LAZY_MAP_ENTRY_RE.findall(hash_map):
            names.add(f"{aliases.get(chunk_id, chunk_id)}.{digest}.js")
        recognized += 1
    if recognized != body.count(_LAZY_PREFIX):
        # 못 읽은 형태를 넘기면 빈틈이 조용히 되살아난다.
        raise RuntimeError(f"unrecognized webpack chunk list format in {path}")
    base = _asset_base(path) + "/_next/static/chunks/"
    # 워커 청크 이름에는 공백이 들어간다("WTS Socket Worker").
    return {base + urllib.parse.quote(name, safe="/%") for name in names}


# 토스 번들은 엔드포인트를 `host:"cert",method:"GET",path:"/api/v1/..."` 삼중으로 박아둔다.
# 경로만 정규식으로 긁으면 두 가지를 통째로 잃는다:
#
#   1. **동적 세그먼트가 잘린다.** 경로 스크레이프 정규식은 `[` 에서 멈추므로
#      `/api/v1/asset-snapshot/chart/[range]/[stepUnit]` 이 `/api/v1/asset-snapshot/chart`
#      로 저장된다. 그 잘린 경로를 프로브하면 당연히 404 다 — 2026-08-03 스윕에서
#      85개가 잘린 키로 들어갔고 그중 33개가 그렇게 `not-found` 로 사장됐다.
#      재확인(2026-08-24)해보니 `trading/stocks/{stockCode}/average-price` 는 실제로는
#      `invalid.stock-code` 400 을 주는 살아있는 엔드포인트였다.
#
#   2. **호스트를 짐작하게 된다.** 토스는 wts-api/wts-info-api/wts-cert-api 를 섞어 쓴다.
#      프로브가 호스트를 순회하며 추측하느라 틀린 호스트의 404 를 정답으로 기록했다.
#
# 삼중을 그대로 읽으면 둘 다 사라진다.
# www·service 는 큰따옴표, mts 는 백틱으로 적는다.
TRIPLE_RE = re.compile(
    r'host:(["`])([a-z\-]+)\1,method:\1([A-Z]+)\1,path:\1(/api/v\d+/[^"`]+)\1')

# 번들 토큰 → 실제 호스트. 두 개의 독립 관측으로 확정(2026-08-24):
# `/api/v1/account/list` 는 토큰이 launcher 인데 wts-api 로 나가고,
# `/api/v1/profit/overview` 는 토큰이 cert 인데 wts-cert-api 로 나간다.
HOST_TOKEN = {"launcher": "wts-api", "cert": "wts-cert-api", "info": "wts-info-api"}
# mts 의 같은 토큰은 다른 서버다. 호스트 앱 번들의 apiHost 표에서 확인(2026-12-27).
# WTS 세션이 통하는지는 확인하지 않았다.
MTS_HOST_TOKEN = {"launcher": "api", "cert": "cert-api", "info": "info-api",
                  "docs": "docs-api", "og": "og-api"}

# 잘린 형태인데 **실재하는** 엔드포인트. 여기 넣으려면 두 가지를 확인할 것:
#   1. 라이브로 200 이 오고, `/{param}` 버전과 **응답 스키마가 다르다** (같으면 그냥 그림자다)
#   2. 우리 코드가 그 경로를 그대로 부른다
#
# IMPLEMENTED 패턴으로 자동 판정하려 했으나 그건 가족 접두사라서 과복원한다 —
# 코드가 v3 만 부르는 my-assets/transactions/markets 의 v1 형태까지 되살아났다.
REAL_SHADOWS = {
    # 번들은 `/{date}` 만 선언하지만 날짜 없는 쪽이 별개 API 다. `rate` 필드는
    # 여기에만 있고 주문 경로가 그걸 읽는다. `/{date}` 는 usdMidRate 만 준다.
    # (2026-08-25 라이브 확인)
    "/api/v1/exchange/usd/base-exchange-rate",
}

# Contracts verified from a concrete call-site/static bundle trace but assembled
# dynamically enough that the generic string extractor cannot recover them.
# Keeping these in the generated inventory lets the weekly monitor retain and
# diff every endpoint tossctl actually calls, including safe write surfaces.
CURATED_CONTRACTS = {
    "/api/v2/trading/orders/histories/all/pending": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "partial",
        "note": "Build zohm1Acaa2LR63_36yS6O, chunk 9100-d49ee1a7b36fa188.js, module 64370 export YB: CERT GET with accountKey and no query/body. Read-only live check on 2026-09-14 returned result.body array and result.totalCount number; no nonempty row observed. Existing v1 remains live and implemented. See change-analysis/2026-09-14-wts.md.",
    },
    "/api/v3/trading/my-orders/completed": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Build zohm1Acaa2LR63_36yS6O, module 64370 export NQ; CERT GET with accountKey. Live-verified on 2026-09-14: optional kr/us market, executedOnly=false, size/number and server key cursor; result.body nonempty order rows, pagingParam and lastPage. Used by orders completed --all-dates and completed_orders all_dates. Optional filter enum remains unexposed. See change-analysis/2026-09-14-wts.md.",
    },
    "/api/v2/trading/my-orders/markets/{market}/by-date/completed": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "partial",
        "note": "Existing internal/client/completed_orders.go call contract and HTTP fixtures: kr|us; range.from, range.to, size, number; result.body array. Both markets returned HTTP 200 with explicit empty body arrays after reauthentication on 2026-09-14. Retained independently of new bundle routes.",
    },
    "/api/v3/my-assets/transactions/markets/{market}": {
        "method": "GET",
        "host": "wts-api",
        "evidence": "partial",
        "note": "Existing internal/client/transactions.go call contract and HTTP fixtures: kr|us; size, filters, range.from, range.to, optional number. Reused by local history and runtime probes. Live validation on 2026-09-11 was unavailable because the WTS session returned 401.",
    },
    "/api/v1/trade-purpose-verification/my-data/account/exists": {
        "method": "GET",
        "host": "wts-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static route is exact, but repeated read-only calls with a valid session alternated between boolean 200 and 400 on 2026-09-03. Removed from accumulate funding-status and monitoring until the missing state/header or stable response contract is identified.",
    },
    "/api/v1/user-price-alimy/{stockCode}/{currency}/{targetPrice}": {
        "method": "DELETE",
        "host": "wts-api",
        "evidence": "verified",
        "note": "Exact DELETE contract verified by WTS static analysis on 2026-09-03. Exposed through preview/confirm/post-read verification.",
    },
    "/api/v2/share-holdings/folders": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static call contract: create a user-defined holdings folder with {folderType,name,items}. Exact enum and live UI response still require capture before implementation.",
        "mutation": {
            "writes_state": True,
            "risk_level": "preference",
            "reversibility": "reversible",
            "approval": "per-execution",
        },
    },
    "/api/v2/share-holdings/folders/{folderKey}": {
        "method": "DELETE",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static call contract: delete one holdings folder. Folder identity, ordering, and membership cannot be restored exactly; live UI capture is required before implementation.",
        "mutation": {
            "writes_state": True,
            "risk_level": "destructive",
            "reversibility": "irreversible",
            "approval": "per-execution+irreversible-acknowledgement",
        },
    },
    "/api/v2/share-holdings/folders/name/{folderKey}": {
        "method": "PUT",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static call contract: rename a holdings folder with {name}. Live UI capture is required before implementation.",
        "mutation": {
            "writes_state": True,
            "risk_level": "preference",
            "reversibility": "reversible",
            "approval": "per-execution",
        },
    },
    "/api/v2/share-holdings/folders/move": {
        "method": "PUT",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static call contract: reorder folders with {folderKeys}. Live UI capture is required before implementation.",
        "mutation": {
            "writes_state": True,
            "risk_level": "preference",
            "reversibility": "reversible",
            "approval": "per-execution",
        },
    },
    "/api/v2/share-holdings/folders/items": {
        "method": "PUT",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static call contract: move a holding with {folderItemKey,toFolderKey,beforeFolderItemKey}. Live UI capture is required before implementation.",
        "mutation": {
            "writes_state": True,
            "risk_level": "preference",
            "reversibility": "reversible",
            "approval": "per-execution",
        },
    },
    "/api/v2/share-holdings/folders/validate-name": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static read-like validation contract {name}; no state change expected, but live response is not captured.",
        "mutation": {
            "writes_state": False,
            "risk_level": "none",
            "reversibility": "not-applicable",
            "approval": "none",
        },
    },
    "/api/v1/paper/init": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "The exact empty-body contract is implemented behind the paper-trading experiment. A controlled live call returned an opaque 500 on 2026-09-03, so enrollment remains rollout-blocked; no education bypass parameter was found.",
        "mutation": {
            "writes_state": True,
            "risk_level": "simulation-enrollment",
            "reversibility": "unknown",
            "approval": "simulation-execute",
        },
    },
    "/api/v1/paper/cash-balance": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03: returns isolated simulated orderableAmount; paper order and cancellation changed only the paper ledger.",
    },
    "/api/v1/paper/deposit": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03 with a whole-number amount; the receipt and follow-up balance remained isolated to the paper ledger.",
        "mutation": {
            "writes_state": True,
            "risk_level": "simulation",
            "reversibility": "unknown",
            "approval": "simulation-execute",
        },
    },
    "/api/v1/paper/education/lecture-video": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static paper-education lecture lookup. The server-side eligibility relationship is not yet verified.",
    },
    "/api/v1/paper/education/summary": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03. Eligibility and allCompleted were false while paper prepare/create still succeeded, so these flags are reported but not treated as a client-side order prerequisite.",
    },
    "/api/v1/paper/education/session/{action}": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static session actions are open, heartbeat, close, and complete. Completion is an education/eligibility attestation and must remain human-driven until the legitimate flow and receipt are verified.",
        "mutation": {
            "writes_state": True,
            "risk_level": "eligibility",
            "reversibility": "unknown",
            "approval": "human-only",
        },
    },
    "/api/v1/paper/education/redirect-push": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Sends a Toss-app push that redirects the user to required online education. It does not bypass education.",
        "mutation": {
            "writes_state": True,
            "risk_level": "notification",
            "reversibility": "irreversible",
            "approval": "per-execution",
        },
    },
    "/api/v2/paper/dashboard/asset/sections/all": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Read-like static contract with {types:[section]}; response schema and paper-only account isolation remain unverified.",
        "mutation": {
            "writes_state": False,
            "risk_level": "none",
            "reversibility": "not-applicable",
            "approval": "none",
        },
    },
    "/api/v1/paper/trading/orders/histories/all/pending": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03 before and after a simulated cancellation; the created order appeared only in this paper pending ledger and disappeared after cancel.",
    },
    "/api/v2/paper/trading/my-orders/markets/us-opt/by-date/completed": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03; the cancelled simulated option order appeared in the completed paper history.",
    },
    "/api/v2/paper/trading/order/prepare": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03 with the implemented normalized option intent. authRequired:null and an absent orderKey are valid paper responses and do not authorize any live order.",
        "mutation": {
            "writes_state": False,
            "risk_level": "simulation",
            "reversibility": "not-applicable",
            "approval": "none",
        },
    },
    "/api/v2/paper/trading/order/create": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03. The client propagates X-Order-Key only when prepare supplies one; an observed no-key response created an order exclusively in the paper pending ledger.",
        "mutation": {
            "writes_state": True,
            "risk_level": "simulation",
            "reversibility": "irreversible",
            "approval": "simulation-execute",
        },
    },
    "/api/v2/paper/trading/order/cancel/prepare/{date}/{orderNo}": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03 against an isolated pending order. The response may omit orderKey; the execute request must omit X-Order-Key in that case.",
        "mutation": {
            "writes_state": False,
            "risk_level": "simulation",
            "reversibility": "not-applicable",
            "approval": "none",
        },
    },
    "/api/v3/paper/trading/order/cancel/{date}/{orderNo}": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03. Cancellation cleared the paper pending ledger and the order appeared as cancelled in paper completed history; no live account state was touched.",
        "mutation": {
            "writes_state": True,
            "risk_level": "simulation",
            "reversibility": "irreversible",
            "approval": "simulation-execute",
        },
    },
    "/api/v3/paper/trading/order/bulk-cancel/prepare": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03 with two pending simulated orders. The exact orderCancels array preserves after-market and reservation flags independently.",
        "mutation": {
            "writes_state": False,
            "risk_level": "simulation",
            "reversibility": "not-applicable",
            "approval": "none",
        },
    },
    "/api/v3/paper/trading/order/bulk-cancel": {
        "method": "POST",
        "host": "wts-cert-api",
        "evidence": "verified",
        "note": "Live-verified on 2026-09-03: two simulated orders were cancelled with failedCancelCount=0 and the follow-up pending list was empty.",
        "mutation": {
            "writes_state": True,
            "risk_level": "simulation",
            "reversibility": "irreversible",
            "approval": "simulation-execute",
        },
    },
    "/api/v3/paper/trading/order/{orderNo}/available-actions": {
        "method": "GET",
        "host": "wts-cert-api",
        "evidence": "partial",
        "priority": "deferred",
        "note": "Static read contract for the actions currently allowed on one simulated order.",
    },
}

# 라우트가 아닌 것들: 에러 페이지, 정적 자산.
_ROUTE_SKIP = re.compile(r"^/(?:\d{3}|_|api/|assets/|static/)|\.(?:js|css|png|svg|json|webp|ico)$")

# 동적 세그먼트(`/stocks/[code]`)는 그대로 받을 수 없지만, **아무 값이나 넣어도 그
# 라우트의 청크는 그대로 내려온다** (2026-08-03 측정: `/stocks/ZZZZZZ` 가 실제 종목과
# 같은 12개를 준다). 그래서 건너뛰지 않고 치환해서 받는다 — 안 그러면 종목 상세·채권·
# 커뮤니티 글처럼 동적 라우트에만 있는 API 를 통째로 놓친다.
_ROUTE_PARAM = re.compile(r"\[[^\]]*\]")
_ROUTE_TOKEN = "1"


def discover_routes(blob):
    """번들 문자열에서 앱 라우트 후보를 뽑는다. 동적 세그먼트는 치환한다."""
    routes = {"/"}
    for m in re.finditer(r'href:"(/[^"?#]{1,40})"', blob):
        routes.add(m.group(1))
    for m in re.finditer(r'"(/[a-z0-9][a-z0-9\-]{1,25}(?:/[a-z0-9\-\[\]]{1,25}){0,3})"', blob):
        routes.add(m.group(1))
    out = set()
    for r in routes:
        if _ROUTE_SKIP.search(r):
            continue
        out.add(_ROUTE_PARAM.sub(_ROUTE_TOKEN, r))
    return sorted(out)


def _validate_build_id(value):
    if not isinstance(value, str) or not BUILD_ID_RE.fullmatch(value):
        raise ValueError(f"invalid WTS buildId: {value!r}")
    return value


def _html_build_id(html):
    match = re.search(r'"buildId":"((?:[^"\\]|\\.)*)"', html, re.DOTALL)
    if not match:
        return ""
    raw = match.group(1)
    try:
        decoded = json.loads(f'"{raw}"')
    except json.JSONDecodeError as exc:
        raise ValueError(f"malformed WTS buildId JSON string: {raw!r}") from exc
    return _validate_build_id(decoded)


def _base_label(base):
    host = (urllib.parse.urlparse(base).hostname or "").lower()
    if host.endswith(".tossinvest.com"):
        return host.split(".", 1)[0]
    return host or "bundle"


def _add_build_manifest_chunks(build_id, chunks, budget=None, asset_base=DEFAULT_ASSET_BASE):
    if not build_id:
        return None, None
    path = f"{asset_base}/_next/static/{build_id}/_buildManifest.js"
    manifest = fetch(path, budget)
    require_fetched_assets([path], [manifest])
    for chunk_rel in re.findall(r'"(chunks/[^"]+\.js)"', manifest):
        chunks.add(f"{asset_base}/_next/static/" + chunk_rel)
    chunks.update(re.findall(CHUNK_RE, manifest))
    return path, manifest


def _check_discovery_budget(build_ids, chunks, routes):
    counts = {
        "builds": (len(build_ids), DISCOVERY_MAX_BUILDS),
        "chunks": (len(chunks), DISCOVERY_MAX_CHUNKS),
        "routes": (len(routes), DISCOVERY_MAX_ROUTES),
    }
    exceeded = [f"{name}={count}>{limit}" for name, (count, limit) in counts.items() if count > limit]
    if exceeded:
        raise RuntimeError("WTS discovery budget exceeded: " + ", ".join(exceeded))


def _fetch_many(paths, fetcher, max_workers):
    """Fetch in parallel, cancelling queued work as soon as one asset fails."""
    executor = concurrent.futures.ThreadPoolExecutor(max_workers=max_workers)
    futures = [executor.submit(fetcher, path) for path in paths]
    indices = {future: index for index, future in enumerate(futures)}
    results = [None] * len(futures)
    try:
        for future in concurrent.futures.as_completed(futures):
            results[indices[future]] = future.result()
        return results
    except Exception:
        for future in futures:
            future.cancel()
        raise
    finally:
        executor.shutdown(wait=True, cancel_futures=True)


def _crawl_base(byte_budget):
    """현재 모듈 BASE 한 곳을 fixed point 까지 크롤한다.

    `(root_build_id, build_ids:set, chunks:set, routes:set, chunk_bodies:dict, meta:dict)` 반환.
    `fetch()` 가 읽는 모듈 전역 BASE/BASE_ORIGIN 에 의존하므로 호출 전에 호출자가
    그 둘을 대상 베이스로 설정해야 한다.
    """
    base_label = _base_label(BASE)
    idx = fetch("/", byte_budget)
    require_fetched_assets(["/"], [idx])
    root_build_id = _html_build_id(idx)
    if not root_build_id:
        raise RuntimeError(
            f"WTS root response is missing buildId; refusing partial discovery ({BASE})")
    build_ids = {root_build_id} - {""}
    # Each build's manifest lives under the asset prefix of the HTML that
    # declared it; a rolling deploy can serve builds from different prefixes.
    build_bases = {root_build_id: _asset_base(idx)}
    chunks = set(re.findall(CHUNK_RE, idx))
    routes = set(discover_routes(idx))
    fetched_routes = {"/"}
    loaded_builds = set()
    chunk_bodies = {}
    artifacts = [{
        "role": "root_html",
        "base": base_label,
        "path": "/",
        "sha256": _evidence_bundle.sha256_text(idx),
        "bytes": len(idx.encode("utf-8")),
    }]
    routes_404 = set()
    # webpack 목록에만 있는 청크. 서버에 없는 항목이 실제로 있어 404 를 허용하되,
    # HTML·manifest 가 요구하는 `chunks` 의 404 는 계속 수집 실패다.
    lazy = set()
    lazy_404 = set()

    def fetch_chunk(path):
        try:
            return fetch(path, byte_budget)
        except WTSFetchError as exc:
            if exc.status == 404 and path not in chunks:
                return None
            raise

    # Walk builds, chunks, and routes to a fixed point. A rolling deploy can
    # reveal build B from a route declared by build A, and build B can in turn
    # reveal another route served by build C. A hard-coded "second pass" loses
    # C and silently publishes an incomplete catalog.
    for _ in range(32):
        progressed = False

        _check_discovery_budget(build_ids, chunks | lazy, routes)

        new_builds = sorted(build_ids - loaded_builds)
        for build_id in new_builds:
            manifest_path, manifest_body = _add_build_manifest_chunks(
                build_id, chunks, byte_budget,
                build_bases.get(build_id, build_bases[root_build_id]),
            )
            if manifest_path and manifest_body:
                artifacts.append({
                    "role": "build_manifest",
                    "base": base_label,
                    "path": manifest_path,
                    "sha256": _evidence_bundle.sha256_text(manifest_body),
                    "bytes": len(manifest_body.encode("utf-8")),
                })
            loaded_builds.add(build_id)
            progressed = True

        _check_discovery_budget(build_ids, chunks | lazy, routes)

        new_chunks = sorted((chunks | (lazy - lazy_404)) - set(chunk_bodies))
        if new_chunks:
            fetched = dict(zip(new_chunks, _fetch_many(new_chunks, fetch_chunk, 12)))
            lazy_404.update(path for path, body in fetched.items() if body is None)
            if len(lazy_404) > DISCOVERY_MAX_DEAD_LAZY_CHUNKS:
                raise RuntimeError(
                    f"{len(lazy_404)} lazy chunks are missing; refusing partial discovery ({BASE})")
            fetched = {path: body for path, body in fetched.items() if body is not None}
            require_fetched_assets(fetched.keys(), fetched.values())
            for path, body in fetched.items():
                chunk_bodies[path] = body
                artifacts.append({
                    "role": "chunk",
                    "base": base_label,
                    "path": path,
                    "sha256": _evidence_bundle.sha256_text(body),
                    "bytes": len(body.encode("utf-8")),
                })
                routes.update(discover_routes(body))
                lazy.update(lazy_chunks(path, body))
            progressed = True

        _check_discovery_budget(build_ids, chunks | lazy, routes)

        new_routes = sorted(routes - fetched_routes)
        if new_routes:
            route_html = _fetch_many(new_routes, lambda path: fetch_route(path, byte_budget), 8)
            for route, html in zip(new_routes, route_html):
                fetched_routes.add(route)
                if html is None:
                    routes_404.add(route)
                    continue
                routes.update(discover_routes(html))
                chunks.update(re.findall(CHUNK_RE, html))
                if build_id := _html_build_id(html):
                    build_ids.add(build_id)
                    build_bases.setdefault(build_id, _asset_base(html, build_bases[root_build_id]))
            progressed = True

        _check_discovery_budget(build_ids, chunks | lazy, routes)

        if not progressed:
            break
    else:
        raise RuntimeError(
            f"WTS build/route discovery did not converge after 32 passes ({BASE})")

    crawl_meta = {
        "base": base_label,
        "origin": BASE,
        "root_build_id": root_build_id,
        "build_ids": sorted(build_ids),
        "chunk_count": len(chunks | lazy),
        "route_count": len(routes),
        "routes_404": sorted(routes_404),
        "lazy_chunks_404": sorted(lazy_404),
        "artifacts": artifacts,
    }
    return root_build_id, build_ids, chunks | lazy, routes, chunk_bodies, crawl_meta


def _mts_json_script(html, script_id):
    match = re.search(rf'<script id="{script_id}"[^>]*>(.*?)</script>', html, re.DOTALL)
    if not match:
        raise RuntimeError(f"mts root response is missing {script_id}; refusing partial discovery")
    return json.loads(match.group(1))


def _crawl_mts(byte_budget):
    """mts 를 수집한다. 반환 모양은 `_crawl_base` 와 같다.

    Next 가 아니라 마이크로프론트엔드 셸이라 buildId·manifest 가 없다. 대신 루트 HTML 의
    importmap 두 개가 모든 앱의 청크를 적어 두므로 라우트를 훑을 필요가 없다.
    """
    label = _base_label(BASE)
    idx = fetch("/", byte_budget)
    imports = {}
    for script_id in ("importmap-apps", "importmap-host"):
        imports.update(_mts_json_script(idx, script_id)["imports"])
    assets = set(imports.values()) | set(re.findall(r'<script[^>]* src="([^"]+)"', idx))
    outside = sorted(path for path in assets if not path.startswith("/assets/"))
    if outside:
        raise RuntimeError(f"mts import map points outside /assets/: {outside[:3]}")
    chunks = {path for path in assets if path.endswith(".js")}
    if len(chunks) > DISCOVERY_MAX_MTS_CHUNKS:
        raise RuntimeError(
            f"WTS discovery budget exceeded: mts chunks={len(chunks)}>{DISCOVERY_MAX_MTS_CHUNKS}")
    routes = {
        route for app in _mts_json_script(idx, "routes") for route in app.get("entryPatterns", [])
    }
    # 앱마다 따로 배포되므로 청크 목록 전체를 하나의 빌드로 본다.
    build_id = "mts-" + _evidence_bundle.sha256_text("\n".join(sorted(chunks)))[:16]
    ordered = sorted(chunks)
    bodies = _fetch_many(ordered, lambda path: fetch(path, byte_budget), 12)
    require_fetched_assets(ordered, bodies)
    chunk_bodies = dict(zip(ordered, bodies))
    artifacts = [
        {
            "role": role,
            "base": label,
            "path": path,
            "sha256": _evidence_bundle.sha256_text(body),
            "bytes": len(body.encode("utf-8")),
        }
        for role, path, body in [
            ("root_html", "/", idx), *(("chunk", p, b) for p, b in chunk_bodies.items())]
    ]
    crawl_meta = {
        "base": label,
        "origin": BASE,
        "root_build_id": build_id,
        "build_ids": [build_id],
        "chunk_count": len(chunks),
        "route_count": len(routes),
        "routes_404": [],
        "lazy_chunks_404": [],
        "artifacts": artifacts,
    }
    return build_id, {build_id}, chunks, routes, chunk_bodies, crawl_meta


def _merge_mts_paths(web, web_meta, mts, mts_meta):
    """웹 카탈로그에 mts 전용 경로를 더한다. `(전용 경로, 웹에도 있는 경로)` 반환.

    mts 는 다른 서버를 부르므로 웹에 있는 경로의 호스트·메서드는 건드리지 않는다.
    """
    by_shape = {_path_shape(p): p for p in sorted(web)}
    # mts 가 `${e}` 에서 잘린 채 적은 것이 웹에는 온전한 템플릿으로 있으면 그림자다.
    shadows = {p.split("{")[0].rstrip("/") for p in web if "{" in p}
    only, shared = set(), set()
    for path in mts:
        if known := by_shape.get(_path_shape(path)):
            shared.add(known)
        # `…/markets/kr` 처럼 이미 계약을 확인한 템플릿의 구체형은 새 경로가 아니다.
        elif path not in shadows and find_inventory_entry(CURATED_CONTRACTS, path) is None:
            only.add(path)
    web |= only
    web_meta.update({p: mts_meta[p] for p in only if p in mts_meta})
    return only, shared


def collect_paths():
    # www 와 추가 프런트엔드(service)를 각자 origin guard 아래서 크롤해 하나의 blob 으로
    # 병합한다. BASE/BASE_ORIGIN 을 베이스마다 바꿔 끼우고, 하나의 byte budget 으로 전체
    # 발굴량을 묶는다(DISCOVERY_MAX_* 는 합산 상한이 된다). blob 키는 (base, 청크경로) 라
    # 다른 빌드의 동명 청크가 충돌하지 않고, 정렬 덕에 출력은 입력 순서에 무관하다
    # (derive_paths 의 불변식). 끝나면 전역을 원복해 모듈 상태를 더럽히지 않는다.
    byte_budget = DiscoveryByteBudget()
    saved_base, saved_origin = BASE, BASE_ORIGIN
    primary_build_id = None
    all_build_ids, all_bodies = set(), {}
    base_bodies = {}
    base_summaries = []
    all_artifacts = []
    all_routes_404 = []
    all_lazy_404 = []
    chunk_total = route_total = 0
    try:
        for index, base in enumerate([BASE, *EXTRA_BASES]):
            globals()["BASE"] = base
            globals()["BASE_ORIGIN"] = _origin(base)
            root_build_id, build_ids, chunks, routes, chunk_bodies, crawl_meta = (
                _crawl_mts if base == MTS_BASE else _crawl_base)(byte_budget)
            if index == 0:
                primary_build_id = root_build_id
            all_build_ids |= build_ids
            chunk_total += len(chunks)
            route_total += len(routes)
            label = crawl_meta["base"]
            base_bodies[label] = {path: body for path, body in chunk_bodies.items()}
            base_summaries.append({
                "base": label,
                "root_build_id": root_build_id,
                "build_ids": crawl_meta["build_ids"],
                "chunk_count": crawl_meta["chunk_count"],
                "route_count": crawl_meta["route_count"],
                "routes_404_count": len(crawl_meta["routes_404"]),
            })
            all_artifacts.extend(crawl_meta["artifacts"])
            for skipped in crawl_meta["routes_404"]:
                all_routes_404.append(f"{label}:{skipped}")
            all_lazy_404.extend(f"{label}:{path}" for path in crawl_meta["lazy_chunks_404"])
            for path, body in chunk_bodies.items():
                all_bodies[(base, path)] = body
    finally:
        globals()["BASE"], globals()["BASE_ORIGIN"] = saved_base, saved_origin

    # 정렬해서 받는다 — set 순회 순서가 실행마다 달라지면 같은 번들에서 매번 다른
    # 카탈로그가 나온다(한 경로가 PATCH/DELETE 를 둘 다 선언할 때 먼저 읽힌 쪽이 이겼다).
    # mts 는 부르는 서버가 달라 섞지 않고 따로 뽑는다.
    blob = "\n".join(all_bodies[key] for key in sorted(all_bodies) if key[0] != MTS_BASE)
    mts_blob = "\n".join(all_bodies[key] for key in sorted(all_bodies) if key[0] == MTS_BASE)
    globals()["_ROUTE_COUNT"] = route_total
    globals()["_ROLLING_MARKER_PRESENCE"] = {
        marker: marker in blob
        for feature in ROLLING_FEATURES.values()
        for marker in feature["bundle_markers"]
    }
    norm, meta, derive_stats = derive_paths_detailed(blob)

    path_sources = {}
    mts_label = _base_label(MTS_BASE)
    for label in sorted(set(base_bodies) - {mts_label}):
        chunks_for_base = base_bodies[label]
        base_blob = "\n".join(chunks_for_base[p] for p in sorted(chunks_for_base))
        base_paths, _ = derive_paths(base_blob)
        for p in base_paths:
            path_sources.setdefault(p, set()).add(label)

    mts_norm, mts_meta, mts_stats = derive_paths_detailed(mts_blob, MTS_HOST_TOKEN)
    mts_only, mts_shared = _merge_mts_paths(norm, meta, mts_norm, mts_meta)
    for p in mts_only | mts_shared:
        path_sources.setdefault(p, set()).add(mts_label)
    derive_stats["triple_paths"] |= mts_only & mts_stats["triple_paths"]
    derive_stats["regex_only_paths"] |= mts_only & mts_stats["regex_only_paths"]
    for key in ("truncated_shadows_dropped", "test_paths_dropped"):
        derive_stats[key] += mts_stats[key]

    corpus_sha256 = _evidence_bundle.compute_corpus_sha256(
        (_evidence_bundle.artifact_corpus_key(a), a["sha256"]) for a in all_artifacts
    )
    globals()["_LAST_COLLECTION"] = {
        "corpus_sha256": corpus_sha256,
        "artifacts": all_artifacts,
        "bases": sorted(base_summaries, key=lambda b: b["base"]),
        "path_sources": {p: sorted(srcs) for p, srcs in sorted(path_sources.items())},
        "triple_paths": set(derive_stats["triple_paths"]),
        "regex_only_paths": set(derive_stats["regex_only_paths"]),
        "truncated_shadows_dropped": derive_stats["truncated_shadows_dropped"],
        "test_paths_dropped": derive_stats["test_paths_dropped"],
        "routes_404": sorted(set(all_routes_404)),
        "lazy_chunks_404": sorted(all_lazy_404),
    }
    return primary_build_id, sorted(all_build_ids), chunk_total, norm, meta


def _accumulate_consecutive_builds(prior_history, build_ids, checked_at, complete):
    """Retain up to the last ROLLING_BUILD_HISTORY_MAX unique build observations."""
    history = []
    seen = set()
    if isinstance(prior_history, list):
        for item in prior_history:
            if isinstance(item, str) and item and item not in seen:
                history.append({
                    "build_id": item,
                    "first_seen": checked_at,
                    "critical_surface_complete": False,
                })
                seen.add(item)
            elif (
                isinstance(item, dict)
                and isinstance(item.get("build_id"), str)
                and item["build_id"]
                and item["build_id"] not in seen
            ):
                history.append(dict(item))
                seen.add(item["build_id"])
    for bid in sorted(set(build_ids)):
        if bid and bid not in seen:
            history.append({
                "build_id": bid,
                "first_seen": checked_at,
                "critical_surface_complete": bool(complete),
            })
            seen.add(bid)
    return history[-ROLLING_BUILD_HISTORY_MAX:]


def rolling_feature_snapshot(bundle_paths, marker_presence, build_ids, previous, checked_at):
    """Build the generated portion of rollout state while retaining live facts.

    bundle_paths must be captured before curated contracts and runtime probes are
    merged; otherwise a historical override would make a removed route look
    present in the current UI build.
    """
    previous = previous if isinstance(previous, dict) else {}
    out = {}
    for feature_id, spec in sorted(ROLLING_FEATURES.items()):
        prior = previous.get(feature_id, {})
        endpoints = {
            path: path in bundle_paths
            for path in spec["critical_endpoints"]
        }
        markers = {
            marker: bool(marker_presence.get(marker, False))
            for marker in spec["bundle_markers"]
        }
        complete = all(endpoints.values())
        active_builds = sorted(set(build_ids))
        state = {
            "lifecycle": spec["lifecycle"],
            "stability": spec["stability"],
            "checked_at": checked_at,
            "active_build_ids": active_builds,
            "consecutive_builds": _accumulate_consecutive_builds(
                prior.get("consecutive_builds"), active_builds, checked_at, complete
            ),
            "bundle_markers": markers,
            "endpoint_presence": endpoints,
            "critical_surface_complete": complete,
            "promotion_criteria": spec["promotion_criteria"],
        }
        # These are reviewed, privacy-safe facts from controlled live checks or
        # our implementation. The bundle scanner cannot regenerate them.
        for retained in ("live_observations", "implementation", "promotion_review", "notes"):
            if retained in prior:
                state[retained] = prior[retained]
        out[feature_id] = state
    return out


# 토스가 번들에 함께 싣는 내부 테스트 도구 경로. tossctl 이 쓸 수 없고 자주 바뀌어
# 변경 알림만 늘린다. `…-mock-trade`(모의거래 이수)와 `is-tester` 는 실제 기능이다.
_TEST_PATH_RE = re.compile(
    r"/(?:test|mock|test-[^/]+|[^/]+-test|is-test-account|(?:[^/]+-)?mock-broker)(?:/|$)"
)

# prefixUrl 을 따로 둔 클라이언트가 쓰는 앞 슬래시 없는 경로. `${expr}` 는 자르지 않고
# {param} 으로 남긴다 — 자르면 실재하지 않는 상위 경로가 된다.
_SLASHLESS_RE = re.compile(
    r"[\"'`](api/v[0-9]+/(?:[a-zA-Z0-9/_.\-]|\{\w+\}|\$\{[^{}`]*\})+)")


def _path_shape(path):
    return re.sub(r"\{[^}]*\}", "{}", path)


def _slashless_paths(blob, known):
    """앞 슬래시 없는 경로 중 `known` 에 (이름만 다른 것 포함) 없는 것."""
    by_shape = {}
    for raw in _SLASHLESS_RE.findall(blob):
        path = _normalize("/" + re.sub(r"(?:\$\{[^{}]*\})+", "{param}", raw))
        by_shape.setdefault(_path_shape(path), set()).add(path)
    known_shapes = {_path_shape(p) for p in known}
    # 같은 경로가 `{companyCode}` 와 `${e}` 로 함께 나오면 이름 있는 쪽을 남긴다.
    return {
        min(paths, key=lambda p: ("{param}" in p, p))
        for shape, paths in by_shape.items() if shape not in known_shapes
    }


def derive_paths_detailed(blob, host_token=HOST_TOKEN):
    """Extract normalized paths, triple metadata, and extraction provenance stats."""
    methods, hosts = {}, {}
    for _, token, method, path in TRIPLE_RE.findall(blob):
        p = _normalize(path)
        methods.setdefault(p, set()).add(method)
        if host := host_token.get(token):
            hosts[p] = host
    meta = {}
    for p, ms in sorted(methods.items()):
        meta[p] = {"method": ",".join(sorted(ms))}
        if p in hosts:
            meta[p]["host"] = hosts[p]

    raw = set(re.findall(r"/api/v[0-9]+/[a-zA-Z0-9/_.\-]+", blob))
    triple_paths = set(meta)
    norm = set(meta)
    # 삼중 경로를 `[` 에서 자른 형태는 스크레이프에도 잡힌다. 대개는 실재하는
    # 엔드포인트가 아니라 같은 정의의 잘린 그림자이므로 버린다 — 남기면 프로브가
    # 그걸 때려 404 를 쌓는다.
    #
    # **단, REAL_SHADOWS 는 예외다.** 잘린 형태가 진짜 엔드포인트인 경우가 있다 —
    # 그렇게 지웠다가 실제 구현이 카탈로그에서 사라진 적이 있다(2026-08-25).
    shadows = {p.split("{")[0].rstrip("/") for p in meta if "{" in p} - set(meta) - REAL_SHADOWS
    dropped_shadows = set()
    for p in raw:
        p = _normalize(p)
        if p in shadows:
            dropped_shadows.add(p)
            continue
        norm.add(p)
    norm |= _slashless_paths(blob, norm)
    test_paths = {p for p in norm if _TEST_PATH_RE.search(p)}
    norm -= test_paths
    triple_paths -= test_paths
    meta = {p: facts for p, facts in meta.items() if p not in test_paths}
    stats = {
        "test_paths_dropped": len(test_paths),
        "triple_paths": triple_paths,
        "regex_only_paths": norm - triple_paths,
        "truncated_shadows_dropped": len(dropped_shadows),
    }
    return norm, meta, stats


def derive_paths(blob):
    """번들 텍스트에서 (정규화된 경로 집합, 경로별 메타) 를 뽑는다.

    네트워크와 분리된 순수 함수다. 이 안의 두 규칙 — 삼중 정의 우선, 그림자 제거 —
    에서 실제로 사고가 두 번 났다(실재 경로 삭제, 실행마다 다른 결과). 테스트가
    가능하려면 fetch 와 떨어져 있어야 한다.

    **입력 순서에 의존하지 않는다.** 청크를 읽는 순서가 달라도 결과가 같아야 한다 —
    한 경로가 여러 메서드를 선언할 때 먼저 읽힌 쪽이 이기면 같은 번들에서 매번
    다른 카탈로그가 나온다.
    """
    norm, meta, _ = derive_paths_detailed(blob)
    return norm, meta


def _normalize(p):
    """Go 템플릿·동적 세그먼트·숫자 id 를 하나의 identity 로 통일한다."""
    p = GO_FMT_VERB_RE.sub("{param}", p)
    p = re.sub(r"\[([^\]]*)\]", lambda m: "{" + (m.group(1) or "id") + "}", p)
    p = re.sub(r"/[0-9]{3,}(?=/|$)", "/{id}", p)
    return p.rstrip("/.")


def _legacy_key(p):
    """잘린 옛 카탈로그 키. `/api/v1/profit/{profitType}/{key}` → `/api/v1/profit`."""
    return p.split("/{")[0].rstrip("/") if "/{" in p else p


def find_override(path, overrides, known_paths=None):
    """Resolve an exact override, or a safe legacy-key override."""
    ov = overrides.get(path)
    legacy = _legacy_key(path)
    if not ov and (known_paths is None or legacy not in known_paths):
        ov = overrides.get(legacy)
    return ov


def apply_override_metadata(entry, override):
    """Fill bundle metadata gaps with independently verified override facts.

    Bundle-derived facts remain authoritative when present. Curated metadata is
    only a fallback for contracts such as write endpoints whose request method
    is assembled in a way the bundle extractor cannot recover.
    """
    if not override:
        return
    for key in ("method", "host", "evidence", "implemented_methods", "deferred_methods"):
        if override.get(key) and not entry.get(key):
            entry[key] = override[key]


def classify(path, overrides, known_paths=None):
    ov = find_override(path, overrides, known_paths)
    if ov:
        return ov["status"], ov.get("note", "")
    for pat in IMPLEMENTED:
        if re.search(pat, path):
            return "implemented", ""
    for pat, reason in EXCLUDED:
        if re.search(pat, path):
            return "excluded", reason
    return "candidate", ""


def recommendation(path, status, note, override):
    """Return candidate priority without discarding audited triage context."""
    if status != "candidate":
        return "", note
    # An audited verdict (deferred/rejected) outranks the RECOMMENDED patterns;
    # without this, a rejected override that matches a pattern resurfaces as "next".
    if override and override.get("priority") in ("deferred", "rejected"):
        return override["priority"], note
    for pattern, default_note in RECOMMENDED:
        if re.search(pattern, path):
            return "next", note or default_note
    return "", note


def _run_go_inventory(repo_root, mode):
    project_root = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
    command = [
        "go", "run", "./tools/wtsinventory",
        "-mode", mode,
        "-root", os.path.abspath(repo_root),
    ]
    if mode == "exposures":
        command.extend(["-roots", ",".join(GO_WTS_SOURCE_ROOTS)])
    result = subprocess.run(
        command,
        cwd=project_root,
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode != 0:
        raise RuntimeError(f"Go inventory {mode} failed: {result.stderr.strip()}")
    return json.loads(result.stdout)


def discover_go_exposures(repo_root):
    """Return production WTS endpoint literals and the Go files that own them.

    This is the Go exposure adapter for the inventory module. It deliberately
    ignores tests and query strings: classification owns endpoint identity,
    while request fixtures and query values remain implementation details.
    Dynamic suffixes still classify through the existing anchored family
    patterns (for example ``/wts-login-extend/doc/``).
    """
    exposures = {}
    for raw, owners in _run_go_inventory(repo_root, "exposures").items():
        path = _normalize(raw)
        exposures.setdefault(path, set()).update(owners)
    return {path: sorted(owners) for path, owners in exposures.items()}


def discover_go_probes(repo_root):
    """Read the exact probe list returned by the Go monitor runtime."""
    probes = _run_go_inventory(repo_root, "probes")
    for probe in probes:
        probe["path"] = _normalize(probe["path"])
    return probes


def _probe_inventory_path(path):
    """Turn fixed probe symbols into the reusable endpoint template they verify."""
    path = re.sub(
        r"(^/api/v[12]/company-events/)(?:[0-9]+|\{id\})(?=/)",
        r"\1{eventId}", path, count=1,
    )
    path = re.sub(
        r"(^/api/v1/reasoning/indices/)[A-Z][A-Z0-9]+(?=/detail$)",
        r"\1{indexCode}", path, count=1,
    )
    path = re.sub(
        r"(^/api/v1/asset-snapshot/(?:all-accounts/)?chart)/ONE_MONTH/DAY$",
        r"\1/{range}/{stepUnit}",
        path,
    )
    path = re.sub(
        r"(^/api/v2/dashboard/wts/overview/tics/)[0-9]+(?=/)",
        r"\1{id}",
        path,
        count=1,
    )
    path = re.sub(
        r"(^/api/v1/earning-call/events/)(?:[0-9]+|\{id\})(?=/info$)",
        r"\1{eventId}",
        path,
        count=1,
    )
    for prefix in ("stock-infos", "stock-prices", "index-prices", "index-infos"):
        path = re.sub(
            rf"(^/api/v[0-9]+/{prefix}/)[A-Z][A-Z0-9]{{5,}}",
            rf"\1{{code}}",
            path,
            count=1,
        )
    path = re.sub(r"(^/api/v2/stock-infos/consensus/)[A-Z][A-Z0-9]{5,}$", r"\1{stockCode}", path)
    path = re.sub(
        r"(^/api/v2/news/companies/|^/api/v1/stock-detail/companies/)(?:[0-9]{6}|\{id\})(?=$|/filings$)",
        r"\1{companyCode}",
        path,
    )
    path = re.sub(
        r"(^/api/v1/user-price-alimy/)[A-Z][A-Z0-9]{5,}$",
        r"\1{stockCode}",
        path,
        count=1,
    )
    path = re.sub(r"(^/api/v4/calendar/monthly/)[^/]+$", r"\1{month}", path)
    path = re.sub(
        r"(^/api/v3/my-assets/transactions/markets/)(?:kr|us)$",
        r"\1{market}",
        path,
    )
    return path


def find_inventory_entry(endpoints, path):
    """Find an exact or explicitly templated inventory entry."""
    normalized = _normalize(path.split("?", 1)[0])
    if normalized in endpoints:
        return endpoints[normalized]

    for candidate, entry in endpoints.items():
        pattern = re.escape(candidate)
        pattern = re.sub(r"\\\{[^}]+\\\}", r"[^/]+", pattern)
        if re.fullmatch(pattern, normalized):
            return entry

    return None


def hosts_compatible(path, actual, inventory):
    if actual == inventory:
        return True
    aliases = KNOWN_HOST_ALIASES.get(_normalize(path.split("?", 1)[0]))
    return aliases == {actual, inventory}


def probe_inventory_mismatches(probes, endpoints):
    """Return every missing or contradictory probe/inventory fact."""
    mismatches = []
    for probe in probes:
        entry = find_inventory_entry(endpoints, probe["path"])
        if not entry:
            mismatches.append((probe["name"], "inventory", probe["path"], "missing"))
            continue
        observed = entry.get("observed", {})
        known_host = entry.get("host") or observed.get("host")
        known_method = entry.get("method") or observed.get("method")
        if not known_host:
            mismatches.append((probe["name"], "host", probe["host"], "missing"))
        elif not hosts_compatible(probe["path"], probe["host"], known_host):
            mismatches.append((probe["name"], "host", probe["host"], known_host))
        if not known_method:
            mismatches.append((probe["name"], "method", probe["method"], "missing"))
        elif probe["method"] not in known_method.split(","):
            mismatches.append((probe["name"], "method", probe["method"], known_method))
    return mismatches


def parse_args(argv=()):
    parser = argparse.ArgumentParser(description="Extract and classify Toss WTS API endpoints.")
    parser.add_argument(
        "--evidence-dir",
        default=os.environ.get("WTS_EVIDENCE_DIR", ""),
        help="optional directory to seal manifest.json, observations.json, and limitations.json",
    )
    return parser.parse_args(list(argv))


def _fallback_collection(bundle_paths, bundle_triple_paths, build_id, build_ids, n_chunks):
    synthetic_items = [
        ("bundle:endpoint:" + p, _evidence_bundle.sha256_text(p))
        for p in sorted(bundle_paths)
    ]
    corpus_sha256 = _evidence_bundle.compute_corpus_sha256(synthetic_items)
    return {
        "corpus_sha256": corpus_sha256,
        "artifacts": [],
        "bases": [{
            "base": "bundle",
            "root_build_id": build_id,
            "build_ids": sorted(set(build_ids)),
            "chunk_count": n_chunks,
            "route_count": globals().get("_ROUTE_COUNT", 0),
            "routes_404_count": 0,
        }],
        "path_sources": {p: ["bundle"] for p in bundle_paths},
        "triple_paths": set(bundle_triple_paths),
        "regex_only_paths": set(bundle_paths) - set(bundle_triple_paths),
        "truncated_shadows_dropped": 0,
        "test_paths_dropped": 0,
        "routes_404": [],
        "lazy_chunks_404": [],
    }


def main(argv=()):
    args = parse_args(argv)
    repo_root = os.path.abspath(os.path.join(os.path.dirname(__file__), ".."))
    evidence_dir = None
    if args.evidence_dir:
        try:
            evidence_dir = _evidence_bundle.validate_evidence_dir(args.evidence_dir, repo_root=repo_root)
        except ValueError as exc:
            print(f"ERROR: {exc}", file=sys.stderr)
            return 2

    prev = {}
    if os.path.exists(CATALOG):
        with open(CATALOG, encoding="utf-8") as source:
            prev = json.load(source)
    overrides = prev.get("overrides", {})
    prev_eps_map = prev.get("endpoints", {})
    prev_eps = set(prev_eps_map.keys())

    globals()["_LAST_COLLECTION"] = None
    build_id, build_ids, n_chunks, paths, meta = collect_paths()
    if not paths:
        # Never overwrite the catalog on a failed/empty fetch — that would
        # look like "every endpoint was removed". Bail loudly instead.
        print("ERROR: no endpoints extracted (fetch failed?)", file=sys.stderr)
        return 1
    if incomplete_unchanged_build(
        catalog_build_ids(prev), build_ids,
        prev.get("chunk_count"), n_chunks,
    ) or suspicious_inventory_shrink(len(prev_eps), len(paths)):
        # A partial route/chunk fetch once collapsed 1,112 known paths to 325
        # while the WTS build id itself was unchanged. Treat that as collection
        # failure, not as a mass endpoint deletion, and preserve the catalog.
        print(
            f"ERROR: extracted endpoint count collapsed from {len(prev_eps)} to {len(paths)}; "
            "refusing to overwrite the catalog",
            file=sys.stderr,
        )
        return 1

    # Capture raw bundle observations before curated contracts and runtime probes
    # are merged. Both rollout tracking and bundle-removal regression detection
    # depend on preserving raw bundle presence separately from retained contracts.
    bundle_paths = set(paths)
    bundle_triple_paths = set(meta.keys())
    collection = globals().get("_LAST_COLLECTION") or _fallback_collection(
        bundle_paths, bundle_triple_paths, build_id, build_ids, n_chunks
    )
    # `bundle_present` 는 tossctl 이 쓰는 WTS 번들(www·service) 기준이다. mts 에만 남은
    # 경로를 present 로 세면 웹에서 사라진 구현 경로가 가려진다.
    mts_only = {p for p, srcs in collection["path_sources"].items()
                if srcs == [_base_label(MTS_BASE)]}
    bundle_paths -= mts_only

    # The web bundle sometimes omits a reusable dynamic template even though
    # monitor.Probes executes a concrete representative URL. Merge those
    # runtime contracts into the generated inventory so host/method checks do
    # not depend on a hard-coded stock symbol surviving bundle extraction.
    probe_paths = set()
    for probe in discover_go_probes(repo_root):
        path = _probe_inventory_path(probe["path"])
        probe_paths.add(path)
        paths.add(path)
        facts = meta.setdefault(path, {})
        methods = set(facts.get("method", "").split(",")) - {""}
        methods.add(probe["method"])
        facts["method"] = ",".join(sorted(methods))
        facts.setdefault("host", probe["host"])

    curated_paths = set(CURATED_CONTRACTS.keys())
    for path, contract in CURATED_CONTRACTS.items():
        paths.add(path)
        facts = meta.setdefault(path, {})
        for key, value in contract.items():
            facts.setdefault(key, value)

    # 이번 추출에서 없어진 옛 키 — 잘린 그림자가 정식 경로로 승격되면 여기 들어온다.
    gone = prev_eps - paths
    today = os.environ.get("WTS_DATE") or datetime.date.today().isoformat()
    endpoints, counts = {}, {"implemented": 0, "candidate": 0, "excluded": 0}
    next_count = 0
    path_sources = collection["path_sources"]
    triple_paths = collection["triple_paths"]
    for p in sorted(paths):
        override = find_override(p, overrides, paths)
        status, note = classify(p, overrides, paths)
        priority, note = recommendation(p, status, note, override)
        entry = {"status": status}
        if note:
            entry["note"] = note
        # priority="next": curated high-value candidates worth adding next.
        # An audited blocker is retained as deferred until its stated trigger
        # changes; regeneration must not put it back into the active queue.
        if priority:
            entry["priority"] = priority
        if priority == "next":
            next_count += 1
        # first_seen lifecycle: preserve prior date so churn is visible.
        # 번들 삼중에서 온 호스트·메서드. 프로브가 호스트를 추측하지 않도록 남긴다.
        if m := meta.get(p):
            entry.update(m)
        # 일부 쓰기 계약은 번들에서 메서드가 동적으로 조립돼 추출기가 놓친다.
        # 별도로 검증해 override 에 남긴 사실은 빈칸만 보완하고, 새 번들 관측값은
        # 절대 덮어쓰지 않는다.
        apply_override_metadata(entry, override)
        # Separate raw bundle observation from injected probe/curated retention.
        in_bundle = p in bundle_paths
        sources = set()
        if in_bundle or p in mts_only:
            sources.update(path_sources.get(p, ["bundle"]))
        if p in probe_paths:
            sources.add("probe")
        if p in curated_paths:
            sources.add("curated")
        if in_bundle or p in mts_only:
            extraction = "triple" if p in triple_paths else "regex"
        elif p in curated_paths:
            extraction = "curated"
        else:
            extraction = "probe"
        entry["bundle_present"] = in_bundle
        entry["sources"] = sorted(sources)
        entry["extraction"] = extraction
        # first_seen lifecycle: 잘린 옛 키(`/api/v1/profit`)에서 정식 키
        # (`/api/v1/profit/{profitType}/{key}`)로 옮겨온 것은 이력을 이어받는다.
        legacy = _legacy_key(p)
        prior = prev_eps_map.get(p) or (prev_eps_map.get(legacy) if legacy in gone else None) or {}
        entry["first_seen"] = prior.get("first_seen", today)
        # probe: the live-sweep verdict from tools/probe_candidates.py. It is
        # human/agent triage state, not something this extractor can rederive,
        # so it must survive regeneration — otherwise the weekly monitor wipes
        # the backlog triage every Monday and candidates stay undifferentiated
        # forever, which is the problem the sweep exists to fix.
        # 프로브는 사람/에이전트의 트리아지 상태라 재생성을 견뎌야 한다. 다만 **번들이
        # 알려준 호스트와 다른 호스트로 잰 기록은 버린다** — 그건 다른 URL 을 잰 값이다.
        # 2026-08-03 스윕은 호스트를 순회하며 추측했고, 잘린 경로까지 겹쳐 33건이
        # 위양성 `not-found` 로 남았다. 재확인(2026-08-24) 6건 중 5건이 실제로는
        # 살아있는 엔드포인트였다.
        if prior_probe := prior.get("probe"):
            known = entry.get("host")
            if not known or prior_probe.get("host") == known:
                entry["probe"] = prior_probe
        # observed: capture_post_bodies.mjs --sweep 이 기록한 실제 요청의 파라미터
        # 키와 호스트. probe 와 같은 이유로 보존해야 한다 — 이 추출기가 다시
        # 만들어낼 수 없는 관측값이다.
        if prior_obs := prior.get("observed"):
            entry["observed"] = prior_obs
        endpoints[p] = entry
        counts[status] = counts.get(status, 0) + 1
    counts["candidate_next"] = next_count
    # meaningful = real read/trade surface, excluding onboarding/KYC/promo/
    # telemetry noise. This is the honest denominator for "official API covers
    # only a fraction of WTS" — not the raw total.
    counts["meaningful"] = counts["implemented"] + counts["candidate"]

    added = sorted(paths - prev_eps)
    removed = sorted(prev_eps - paths)

    missing_host_count = sum(1 for e in endpoints.values() if not e.get("host"))
    missing_method_count = sum(1 for e in endpoints.values() if not e.get("method"))
    limitations_summary = {
        "routes_404_count": len(collection["routes_404"]),
        "lazy_chunks_404_count": len(collection["lazy_chunks_404"]),
        "test_paths_dropped": collection["test_paths_dropped"],
        "truncated_shadows_dropped": collection["truncated_shadows_dropped"],
        "missing_host_count": missing_host_count,
        "missing_method_count": missing_method_count,
    }
    observations_summary = {
        "bundle_endpoint_count": len(bundle_paths),
        "mts_only_count": len(mts_only),
        "triple_count": len(triple_paths - mts_only),
        "regex_only_count": len(bundle_paths - triple_paths),
    }

    out = {
        "source": "tossinvest.com web bundles (www + service + mts)",
        "build_id": build_id,
        "build_ids": build_ids,
        "chunk_count": n_chunks,
        "total": len(paths),
        "counts": counts,
        "overrides": overrides,
        "endpoints": endpoints,
        "rolling_features": rolling_feature_snapshot(
            bundle_paths,
            globals().get("_ROLLING_MARKER_PRESENCE", {}),
            # 승격 심사는 WTS 빌드의 연속성을 본다.
            [b for b in build_ids if not b.startswith("mts-")],
            prev.get("rolling_features", {}),
            today,
        ),
    }
    # updated_at stamped by caller (CI) to keep runs deterministic; default today
    out["updated_at"] = today
    diff = build_diff(prev, out, added, removed)
    corpus_sha256 = collection["corpus_sha256"]
    evidence_id = _evidence_bundle.make_evidence_id("wts", today, corpus_sha256)
    derived_summary = {
        "probe_injected_count": len(probe_paths),
        "curated_injected_count": len(curated_paths),
        "added_count": len(added),
        "removed_count": len(removed),
        "bundle_removed_implemented_count": len(diff["bundle_removed_implemented"]),
    }
    out["evidence_run"] = {
        "schema_version": _evidence_bundle.SCHEMA_VERSION,
        "evidence_id": evidence_id,
        "captured_at": today,
        "corpus_sha256": corpus_sha256,
        "bases": collection["bases"],
        "observations": observations_summary,
        "derived": derived_summary,
        "limitations": limitations_summary,
    }
    diff["evidence_id"] = evidence_id
    diff["corpus_sha256"] = corpus_sha256

    if evidence_dir is not None:
        manifest = _evidence_bundle.build_manifest(
            evidence_id=evidence_id,
            collector="tools/wts_endpoints.py",
            captured_at=today,
            artifacts=collection["artifacts"],
            observations=observations_summary,
            derived=derived_summary,
            limitations=limitations_summary,
            corpus_sha256=corpus_sha256,
        )
        observations_payload = {
            "evidence_id": evidence_id,
            "captured_at": today,
            "build_id": build_id,
            "build_ids": build_ids,
            "bundle_paths": sorted(bundle_paths),
            "mts_only_paths": sorted(mts_only),
            "triple_paths": sorted(triple_paths),
            "regex_only_paths": sorted(bundle_paths - triple_paths),
            "path_sources": {p: path_sources.get(p, ["bundle"]) for p in sorted(bundle_paths)},
        }
        limitations_payload = {
            "evidence_id": evidence_id,
            "captured_at": today,
            "routes_404": collection["routes_404"],
            "lazy_chunks_404": collection["lazy_chunks_404"],
            "truncated_shadows_dropped": collection["truncated_shadows_dropped"],
            "missing_host_paths": sorted(p for p, e in endpoints.items() if not e.get("host")),
            "missing_method_paths": sorted(p for p, e in endpoints.items() if not e.get("method")),
        }
        _evidence_bundle.write_bundle(
            evidence_dir,
            manifest,
            {
                "observations.json": observations_payload,
                "limitations.json": limitations_payload,
            },
            repo_root=repo_root,
        )

    os.makedirs(os.path.dirname(CATALOG), exist_ok=True)
    with open(CATALOG, "w", encoding="utf-8") as f:
        json.dump(out, f, ensure_ascii=False, indent=2)
        f.write("\n")

    print(f"WTS endpoints: {len(paths)} total "
          f"(implemented {counts['implemented']}, candidate {counts['candidate']}, "
          f"excluded {counts['excluded']}) · root build {build_id} · "
          f"active builds {','.join(build_ids)} · {n_chunks} chunks")
    if added:
        print(f"\n+ {len(added)} NEW since catalog:")
        for p in added:
            print("   +", p, "->", endpoints[p]["status"])
    if removed:
        print(f"\n- {len(removed)} removed:")
        for p in removed:
            print("   -", p)
    if diff["method_changed"]:
        print(f"\n~ {len(diff['method_changed'])} method changed:")
        for change in diff["method_changed"]:
            print("   ~", change["path"], change["before"], "->", change["after"])
    if diff["bundle_removed_implemented"]:
        print(f"\n! {len(diff['bundle_removed_implemented'])} implemented removed from bundle:")
        for p in diff["bundle_removed_implemented"]:
            print("   !", p)
    # machine-readable diff for CI
    if os.environ.get("WTS_DIFF_OUT"):
        with open(os.environ["WTS_DIFF_OUT"], "w", encoding="utf-8") as diff_out:
            json.dump(diff, diff_out, ensure_ascii=False, sort_keys=True)
    return 0


def build_diff(previous, current, added, removed):
    """Return the stable machine payload consumed by the monitor workflow."""
    previous_build = previous.get("build_id", "")
    current_build = current.get("build_id", "")
    previous_builds = catalog_build_ids(previous)
    current_builds = catalog_build_ids(current)
    previous_chunks = previous.get("chunk_count")
    current_chunks = current.get("chunk_count")
    previous_rollouts = previous.get("rolling_features", {})
    current_rollouts = current.get("rolling_features", {})
    rollout_ids = sorted(set(previous_rollouts) | set(current_rollouts))
    rollout_changes = []
    for feature_id in rollout_ids:
        before = previous_rollouts.get(feature_id, {})
        after = current_rollouts.get(feature_id, {})
        comparable_before = {
            "lifecycle": before.get("lifecycle"),
            "stability": before.get("stability"),
            "bundle_markers": before.get("bundle_markers", {}),
            "endpoint_presence": before.get("endpoint_presence", {}),
            "promotion_criteria": before.get("promotion_criteria", {}),
        }
        comparable_after = {
            "lifecycle": after.get("lifecycle"),
            "stability": after.get("stability"),
            "bundle_markers": after.get("bundle_markers", {}),
            "endpoint_presence": after.get("endpoint_presence", {}),
            "promotion_criteria": after.get("promotion_criteria", {}),
        }
        if comparable_before != comparable_after:
            rollout_changes.append(feature_id)

    prev_eps = previous.get("endpoints", {}) if isinstance(previous, dict) else {}
    curr_eps = current.get("endpoints", {}) if isinstance(current, dict) else {}
    bundle_removed_implemented = sorted(
        path
        for path, prev_entry in prev_eps.items()
        if isinstance(prev_entry, dict)
        and prev_entry.get("status") == "implemented"
        and (
            path not in curr_eps
            or (
                prev_entry.get("bundle_present") is True
                and isinstance(curr_eps.get(path), dict)
                and curr_eps[path].get("bundle_present") is False
            )
        )
    )
    # 번들에서 빠진 경로는 probe·curated 메서드만 남으므로 비교 대상이 아니다. mts 전용
    # 경로는 웹 번들에 없어도 양쪽 모두 mts 관측값이면 비교한다.
    method_changed = []
    for path in sorted(set(prev_eps) & set(curr_eps)):
        before, after = prev_eps[path], curr_eps[path]
        if before.get("bundle_present", True) != after.get("bundle_present", True):
            continue
        if after.get("bundle_present") is False and not (
                "mts" in before.get("sources", []) and "mts" in after.get("sources", [])):
            continue
        old, new = before.get("method", ""), after.get("method", "")
        if old and new and set(old.split(",")) != set(new.split(",")):
            method_changed.append({"path": path, "before": old, "after": new})
    return {
        "added": added,
        "removed": removed,
        "method_changed": method_changed,
        "bundle_removed_implemented": bundle_removed_implemented,
        "new_candidates": [
            path for path in added
            if current["endpoints"][path]["status"] == "candidate"
        ],
        "build_changed": bool(previous_builds and current_builds and previous_builds != current_builds),
        "previous_build_id": previous_build,
        "current_build_id": current_build,
        "previous_build_ids": previous_builds,
        "current_build_ids": current_builds,
        "chunk_count_changed": previous_chunks is not None and previous_chunks != current_chunks,
        "previous_chunk_count": previous_chunks,
        "current_chunk_count": current_chunks,
        "rolling_features_changed": bool(rollout_changes),
        "rolling_feature_changes": rollout_changes,
    }


def catalog_build_ids(catalog):
    """Return a stable active-build identity with legacy build_id fallback."""
    explicit = catalog.get("build_ids")
    if isinstance(explicit, list) and explicit:
        return sorted({str(item) for item in explicit if item})
    legacy = str(catalog.get("build_id", ""))
    # Split the short-lived comma-joined representation emitted by development
    # builds so the next generated catalog migrates without false churn.
    return sorted({item for item in legacy.split(",") if item})


def suspicious_inventory_shrink(previous_count, current_count):
    """Flag a likely partial-fetch result without blocking normal API churn."""
    return previous_count >= 100 and current_count < previous_count * 0.75


def incomplete_unchanged_build(previous_build, current_build, previous_chunks, current_chunks):
    """Reject a smaller chunk walk when the immutable Next build did not change."""
    previous_build = sorted(previous_build) if isinstance(previous_build, (list, tuple, set)) else catalog_build_ids({"build_id": previous_build})
    current_build = sorted(current_build) if isinstance(current_build, (list, tuple, set)) else catalog_build_ids({"build_id": current_build})
    return bool(
        previous_build
        and previous_build == current_build
        and previous_chunks is not None
        and current_chunks < previous_chunks
    )


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
