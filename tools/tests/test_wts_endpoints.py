"""tools/wts_endpoints.py 회귀 테스트 — stdlib only, 네트워크 없음.

여기 있는 테스트는 전부 **실제로 났던 사고**를 겨냥한다. 이 도구가 만드는
카탈로그는 "무엇을 구현했고 무엇이 다음 후보인가" 의 단일 진실 원천이라,
도구가 틀리면 잘못된 판단이 연쇄된다.

    python3 -m unittest discover -s tools/tests
"""

import gzip
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", ".."))
sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import wts_endpoints as W  # noqa: E402


def triple(host, method, path):
    return f'(0,n.m)({{host:"{host}",method:"{method}",path:"{path}"}})'


def prepare_inventory_fixture(repo):
    for relative in W.GO_WTS_SOURCE_ROOTS:
        target = os.path.join(repo, relative)
        if relative.endswith(".go"):
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with open(target, "w", encoding="utf-8") as out:
                out.write("package ops\n")
        else:
            os.makedirs(target, exist_ok=True)


class TestNormalize(unittest.TestCase):
    def test_dynamic_segment_becomes_named_placeholder(self):
        # 예전엔 `[` 에서 잘려 경로가 통째로 짧아졌고, 프로버가 그 잘린 경로를
        # 때려 위양성 404 를 33건 쌓았다.
        self.assertEqual(
            W._normalize("/api/v1/asset-snapshot/chart/[range]/[stepUnit]"),
            "/api/v1/asset-snapshot/chart/{range}/{stepUnit}",
        )

    def test_numeric_id_is_normalized(self):
        self.assertEqual(W._normalize("/api/v1/boards/123456"), "/api/v1/boards/{id}")

    def test_unnamed_segment_falls_back_to_id(self):
        self.assertEqual(W._normalize("/api/v1/x/[]"), "/api/v1/x/{id}")


class TestDerivePaths(unittest.TestCase):
    def test_triple_supplies_host_and_method(self):
        norm, meta = W.derive_paths(triple("cert", "GET", "/api/v1/foo"))
        self.assertIn("/api/v1/foo", norm)
        self.assertEqual(meta["/api/v1/foo"]["host"], "wts-cert-api")
        self.assertEqual(meta["/api/v1/foo"]["method"], "GET")

    def test_launcher_token_maps_to_wts_api(self):
        # 두 개의 독립 관측으로 확정한 매핑이다. 틀리면 프로버가 엉뚱한 호스트를
        # 때려 404 를 정답으로 기록한다.
        _, meta = W.derive_paths(triple("launcher", "GET", "/api/v1/account/list"))
        self.assertEqual(meta["/api/v1/account/list"]["host"], "wts-api")

    def test_truncated_shadow_is_dropped(self):
        blob = triple("cert", "GET", "/api/v1/thing/[id]/detail")
        norm, _ = W.derive_paths(blob)
        self.assertIn("/api/v1/thing/{id}/detail", norm)
        self.assertNotIn("/api/v1/thing", norm)

    def test_slashless_paths_are_normalized(self):
        # ky 류 클라이언트는 prefixUrl 을 따로 두고 `api/v1/...` 를 슬래시 없이 넘긴다.
        paths, _ = W.derive_paths(
            'get("api/v3/my-assets/share-holdings/markets/all")'
            '["api/v2/reasoning/currencies/{code}",e]'
            'get(`api/v1/stock-detail/ui/${e}/info`)'
            'get(`api/v2/stock-prices/${t}/period-candles/${e}?${l}`)'
            '"https://example.com/xapi/v1/not-a-path"'
        )
        self.assertEqual(paths, {
            "/api/v3/my-assets/share-holdings/markets/all",
            "/api/v2/reasoning/currencies/{code}",
            "/api/v1/stock-detail/ui/{param}/info",
            "/api/v2/stock-prices/{param}/period-candles/{param}",
        })

    def test_slashless_template_reuses_the_named_declaration(self):
        blob = (
            triple("info", "GET", "/api/v2/stock-prices/[stockCode]/period-candles/[unit]")
            + 'get(`api/v2/stock-prices/${t}/period-candles/${e}`)'
            + '["api/v2/stock-infos/chart-news/{companyCode}"]get(`api/v2/stock-infos/chart-news/${e}`)'
        )
        paths, meta = W.derive_paths(blob)
        self.assertEqual(paths, {
            "/api/v2/stock-prices/{stockCode}/period-candles/{unit}",
            "/api/v2/stock-infos/chart-news/{companyCode}",
        })
        self.assertEqual(meta["/api/v2/stock-prices/{stockCode}/period-candles/{unit}"]["method"], "GET")

    def test_test_and_mock_paths_are_dropped(self):
        blob = (
            triple("cert", "POST", "/api/v1/paper/test/reset")
            + triple("cert", "GET", "/api/v1/account/report/issue/overseas-derivative-mock-trade")
            + '"/api/v1/mock-broker/auto-execution" "/api/v1/account-open/id-card-test"'
            + '"/api/v1/usa-trading-test/cash-balance" "/api/v1/transfer-income/test-reset"'
            + '"api/v1/mock/properties" "/api/v1/option-mock-broker"'
            + '"/api/v1/reasoning/latest" "/api/v1/employee/is-tester"'
        )
        paths, meta, stats = W.derive_paths_detailed(blob)
        self.assertEqual(paths, {
            # 모의거래 이수 확인서는 실제 고객 기능이다.
            "/api/v1/account/report/issue/overseas-derivative-mock-trade",
            "/api/v1/reasoning/latest",
            "/api/v1/employee/is-tester",
        })
        self.assertEqual(set(meta), {"/api/v1/account/report/issue/overseas-derivative-mock-trade"})
        self.assertEqual(stats["test_paths_dropped"], 7)

    def test_real_shadow_survives(self):
        # 2026-08-25: 그림자 제거가 실재하는 엔드포인트를 지웠다. 날짜 없는 쪽은
        # 응답 스키마가 다른 별개 API 이고 주문 경로가 그걸 부른다.
        real = "/api/v1/exchange/usd/base-exchange-rate"
        self.assertIn(real, W.REAL_SHADOWS, "REAL_SHADOWS 에서 빠지면 다시 지워진다")
        norm, _ = W.derive_paths(triple("launcher", "GET", real + "/[date]"))
        self.assertIn(real, norm)
        self.assertIn(real + "/{date}", norm)

    def test_output_does_not_depend_on_input_order(self):
        # 2026-08-24: 청크를 정렬 없이 순회해 같은 번들에서 매번 다른 카탈로그가
        # 나왔다. 한 경로가 두 메서드를 선언하면 먼저 읽힌 쪽이 이겼다.
        a = triple("cert", "PATCH", "/api/v1/dual")
        b = triple("cert", "DELETE", "/api/v1/dual")
        first = W.derive_paths(a + "\n" + b)
        second = W.derive_paths(b + "\n" + a)
        self.assertEqual(first, second, "삽입 순서가 결과를 바꾸면 안 된다")

        # 위 비교만으로는 부족하다. 파이썬 set 순회는 **한 프로세스 안에서는**
        # 해시 시드가 고정이라 삽입 순서와 무관하게 같은 값이 나온다 — 실제
        # 사고는 프로세스 간(= CI 실행 간) 차이였다. 정렬돼 있다는 것이
        # 시드와 무관하게 안정적임을 보장하는 진짜 불변식이다.
        methods = first[1]["/api/v1/dual"]["method"].split(",")
        self.assertEqual(methods, sorted(methods), "메서드는 정렬돼 있어야 시드와 무관하다")
        self.assertEqual(methods, ["DELETE", "PATCH"])


class TestClassify(unittest.TestCase):
    def test_capture_sweep_preserves_existing_source_evidence(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        with open(
            os.path.join(repo, "docs", "reverse-engineering", "wts-endpoints.json"),
            encoding="utf-8",
        ) as source:
            catalog = json.load(source)
        self.assertIn(
            "bundle-literal:",
            catalog["endpoints"]["/api/v1/bond-infos"]["observed"]["source"],
            "the generated catalog must retain hand-audited bundle-call evidence",
        )

    def test_override_beats_everything(self):
        ov = {"/api/v1/account/list": {"status": "candidate", "note": "손으로 뒤집음"}}
        status, note = W.classify("/api/v1/account/list", ov)
        self.assertEqual(status, "candidate")
        self.assertEqual(note, "손으로 뒤집음")

    def test_verified_override_metadata_survives_regeneration(self):
        entry = {"status": "implemented"}
        override = {
            "status": "implemented",
            "method": "DELETE,POST",
            "host": "wts-api",
            "evidence": "verified",
        }

        W.apply_override_metadata(entry, override)

        self.assertEqual(entry["method"], "DELETE,POST")
        self.assertEqual(entry["host"], "wts-api")
        self.assertEqual(entry["evidence"], "verified")

    def test_bundle_metadata_wins_over_curated_override_metadata(self):
        entry = {"status": "implemented", "method": "GET", "host": "wts-info-api"}
        override = {
            "status": "implemented",
            "method": "DELETE,POST",
            "host": "wts-api",
            "evidence": "verified",
        }

        W.apply_override_metadata(entry, override)

        self.assertEqual(entry["method"], "GET")
        self.assertEqual(entry["host"], "wts-info-api")
        self.assertEqual(entry["evidence"], "verified")

    def test_live_concrete_parent_override_does_not_leak_into_templated_child(self):
        parent = "/api/v3/stock-prices"
        child = parent + "/{code}/quotes"
        overrides = {parent: {"status": "candidate", "note": "batch endpoint only"}}
        status, _ = W.classify(child, overrides, {parent, child})
        self.assertEqual(status, "implemented")

    def test_implemented_beats_excluded(self):
        # account/list 는 IMPLEMENTED 이고 account 계열 일부는 EXCLUDED 다.
        status, _ = W.classify("/api/v1/account/list", {})
        self.assertEqual(status, "implemented")

    def test_preference_endpoints_are_implemented(self):
        for path in [
            "/api/v1/user-price-alimy/{stockCode}",
            "/api/v1/user-price-alimy/{stockCode}/{currency}/{targetPrice}",
            "/api/v1/my-assets/hidden-stocks/hide",
            "/api/v1/my-assets/hidden-stocks/show",
            "/api/v2/hidden-stocks",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

    def test_watchlist_implementation_does_not_claim_unimplemented_sibling_writes(self):
        for path in [
            "/api/v1/new-watchlists",
            "/api/v1/new-watchlists/groups",
            "/api/v1/new-watchlists/groups/simple",
            "/api/v1/new-watchlists/groups/{id}",
            "/api/v1/new-watchlists/items",
            "/api/v1/new-watchlists/items/remove",
        ]:
            with self.subTest(path=path):
                self.assertEqual(W.classify(path, {})[0], "implemented")

        for path in [
            "/api/v1/new-watchlists/groups/reorder",
            "/api/v1/new-watchlists/items/move-groups",
            "/api/v1/new-watchlists/items/reorder",
            "/api/v1/new-watchlists/recent/add",
            "/api/v1/new-watchlists/recent/delete",
            "/api/v1/new-watchlists/recent/delete-all",
        ]:
            with self.subTest(path=path):
                self.assertNotEqual(W.classify(path, {})[0], "implemented")

    def test_portfolio_folder_mutations_are_curated_but_deferred(self):
        expected = {
            "/api/v2/share-holdings/folders": ("POST", "reversible"),
            "/api/v2/share-holdings/folders/{folderKey}": ("DELETE", "irreversible"),
            "/api/v2/share-holdings/folders/name/{folderKey}": ("PUT", "reversible"),
            "/api/v2/share-holdings/folders/move": ("PUT", "reversible"),
            "/api/v2/share-holdings/folders/items": ("PUT", "reversible"),
            "/api/v2/share-holdings/folders/validate-name": ("POST", "not-applicable"),
        }
        for path, (method, reversibility) in expected.items():
            with self.subTest(path=path):
                contract = W.CURATED_CONTRACTS[path]
                self.assertEqual(contract["method"], method)
                self.assertEqual(contract["host"], "wts-cert-api")
                self.assertEqual(contract["evidence"], "partial")
                self.assertEqual(contract["priority"], "deferred")
                self.assertEqual(contract["mutation"]["reversibility"], reversibility)

    def test_paper_contracts_distinguish_verified_implementation_from_rollout_readiness(self):
        verified = {
            "/api/v1/paper/cash-balance",
            "/api/v1/paper/deposit",
            "/api/v1/paper/education/summary",
            "/api/v1/paper/trading/orders/histories/all/pending",
            "/api/v2/paper/trading/my-orders/markets/us-opt/by-date/completed",
            "/api/v2/paper/trading/order/prepare",
            "/api/v2/paper/trading/order/create",
            "/api/v2/paper/trading/order/cancel/prepare/{date}/{orderNo}",
            "/api/v3/paper/trading/order/cancel/{date}/{orderNo}",
            "/api/v3/paper/trading/order/bulk-cancel/prepare",
            "/api/v3/paper/trading/order/bulk-cancel",
        }
        for path in verified:
            with self.subTest(path=path):
                contract = W.CURATED_CONTRACTS[path]
                self.assertEqual(contract["host"], "wts-cert-api")
                self.assertEqual(contract["evidence"], "verified")
                self.assertNotIn("priority", contract)
                self.assertEqual(W.classify(path, {})[0], "implemented")

        for path in [
            "/api/v1/paper/deposit",
            "/api/v2/paper/trading/order/create",
            "/api/v3/paper/trading/order/cancel/{date}/{orderNo}",
            "/api/v3/paper/trading/order/bulk-cancel",
        ]:
            self.assertEqual(
                W.CURATED_CONTRACTS[path]["mutation"]["approval"],
                "simulation-execute",
            )

        init = W.CURATED_CONTRACTS["/api/v1/paper/init"]
        self.assertEqual(init["evidence"], "partial")
        self.assertEqual(init["priority"], "deferred")
        self.assertIn("opaque 500", init["note"])
        self.assertEqual(W.classify("/api/v1/paper/init", {})[0], "implemented")

        education = W.CURATED_CONTRACTS["/api/v1/paper/education/session/{action}"]
        self.assertEqual(education["priority"], "deferred")
        self.assertEqual(education["mutation"]["approval"], "human-only")
        self.assertNotEqual(
            W.classify("/api/v1/paper/education/session/{action}", {})[0],
            "implemented",
        )

    def test_account_services_batch_endpoints_are_implemented(self):
        for path in [
            "/api/v1/autotrade/open-banking/creatable",
            "/api/v1/autotrade/open-banking/need-registration",
            "/api/v1/trading/settings/simple-trade",
            "/api/v2/trading/settings/investor-exchange-choice-type",
            "/api/v1/users/settings/me/ats-notification",
            "/api/v1/member-subscriptions/get-option-real-time-tick",
            "/api/v1/securities-transfer/my-accounts",
            "/api/v1/securities-transfer/recent-accounts",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

    def test_account_access_and_banking_link_endpoints_are_implemented(self):
        for path in [
            "/api/v1/user/last-login-info",
            "/api/v1/margin/cert/frozen-account",
            "/api/v2/account/unlock/accident-account/count",
            "/api/v1/trading/open-banking/auto-trading",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

    def test_unstable_trade_purpose_mydata_read_is_deferred(self):
        path = "/api/v1/trade-purpose-verification/my-data/account/exists"
        status, _ = W.classify(path, {})
        self.assertEqual(status, "candidate")
        self.assertEqual(W.CURATED_CONTRACTS[path]["priority"], "deferred")

    def test_notification_status_keeps_unique_reads_and_excludes_duplicates(self):
        for path in [
            "/api/v1/user-alimies",
            "/api/v1/inbox-alimies/has-unread",
            "/api/v1/reasoning/agreement",
            "/api/v1/reasoning-news/count",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

        for path in [
            "/api/v1/ai-issue/sns-release/alimy",
            "/api/v1/fomc-live/alimy",
            "/api/v1/reasoning-contents/alimy/subscription",
            "/api/v2/dashboard/intelligences/all",
        ]:
            with self.subTest(path=path):
                status, note = W.classify(path, {})
                self.assertEqual(status, "excluded")
                self.assertTrue(note)

        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        with open(
            os.path.join(repo, "docs", "reverse-engineering", "wts-endpoints.json"),
            encoding="utf-8",
        ) as source:
            catalog = json.load(source)
        agreement = catalog["overrides"]["/api/v1/reasoning/agreement"]
        self.assertEqual(agreement["method"], "GET")
        self.assertIn("POST mutation remains deferred", agreement["note"])
        endpoint = catalog["endpoints"]["/api/v1/reasoning/agreement"]
        self.assertEqual(endpoint["method"], "GET,POST")
        self.assertEqual(endpoint["implemented_methods"], ["GET"])
        self.assertEqual(endpoint["deferred_methods"], ["POST"])

    def test_asset_snapshot_contracts_are_implemented_without_claiming_truncated_paths(self):
        for path in [
            "/api/v1/asset-snapshot/all-accounts/chart/{range}/{stepUnit}",
            "/api/v1/asset-snapshot/all-accounts/chart/ONE_MONTH/DAY",
            "/api/v1/asset-snapshot/all-accounts/detail-by-date",
            "/api/v1/asset-snapshot/all-accounts/page",
            "/api/v1/asset-snapshot/chart/{range}/{stepUnit}",
            "/api/v1/asset-snapshot/chart/ONE_MONTH/DAY",
            "/api/v1/asset-snapshot/detail-by-date",
            "/api/v1/asset-snapshot/page",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

        for truncated in [
            "/api/v1/asset-snapshot/all-accounts/chart",
            "/api/v1/asset-snapshot/chart",
        ]:
            with self.subTest(path=truncated):
                status, _ = W.classify(truncated, {})
                self.assertNotEqual(status, "implemented")

    def test_asset_snapshot_probe_normalizes_to_bundle_template(self):
        for path in [
            "/api/v1/asset-snapshot/all-accounts/chart/ONE_MONTH/DAY",
            "/api/v1/asset-snapshot/chart/ONE_MONTH/DAY",
        ]:
            with self.subTest(path=path):
                self.assertEqual(
                    W._probe_inventory_path(path),
                    path.removesuffix("/ONE_MONTH/DAY") + "/{range}/{stepUnit}",
                )

    def test_ai_signal_detail_and_sector_simple_are_implemented(self):
        for path in [
            "/api/v1/dashboard/wts/overview/ai-signals/detail",
            "/api/v2/dashboard/wts/overview/tics/{id}/simple",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "implemented")

    def test_index_session_metadata_is_implemented(self):
        status, _ = W.classify("/api/v2/index-infos/{code}", {})
        self.assertEqual(status, "implemented")

    def test_recommendation_preserves_verified_note(self):
        priority, note = W.recommendation(
            "/api/v1/earning-call/user-based",
            "candidate",
            "verified blocker",
            {},
        )
        self.assertEqual(priority, "next")
        self.assertEqual(note, "verified blocker")

    def test_recommendation_can_be_explicitly_deferred(self):
        priority, note = W.recommendation(
            "/api/v1/r-chart",
            "candidate",
            "no current consumer",
            {"priority": "deferred"},
        )
        self.assertEqual(priority, "deferred")
        self.assertEqual(note, "no current consumer")

    def test_recommendation_keeps_rejected_override(self):
        priority, _ = W.recommendation(
            "/api/v2/dashboard/wts/overview/tics/ranking",
            "candidate",
            "replaced by official sectors",
            {"priority": "rejected"},
        )
        self.assertEqual(priority, "rejected")

    def test_intra_firm_stock_transfer_is_excluded(self):
        status, _ = W.classify("/api/v1/stockinout/intra-firm/histories", {})
        self.assertEqual(status, "excluded")

    def test_foreign_currency_transfer_is_excluded(self):
        # candidate 로 남기면 probe_candidates.py 가 송금 단계를 찔러보게 된다.
        for path in ("/api/v1/foreign-transfer/send/ars", "/api/v1/foreign-currency-account/deactivate"):
            self.assertEqual(W.classify(path, {})[0], "excluded", path)

    def test_dynamic_price_alert_delete_contract_is_curated(self):
        path = "/api/v1/user-price-alimy/{stockCode}/{currency}/{targetPrice}"
        self.assertEqual(W.CURATED_CONTRACTS[path]["method"], "DELETE")
        self.assertEqual(W.CURATED_CONTRACTS[path]["host"], "wts-api")

    def test_company_probe_symbols_map_to_catalog_templates(self):
        for probe, want in {
            "/api/v2/news/companies/005930": "/api/v2/news/companies/{companyCode}",
            "/api/v1/stock-detail/companies/005930/filings": "/api/v1/stock-detail/companies/{companyCode}/filings",
            "/api/v2/stock-infos/consensus/A005930": "/api/v2/stock-infos/consensus/{stockCode}",
        }.items():
            path = W._probe_inventory_path(W._normalize(probe))
            self.assertEqual(path, want)
            self.assertEqual(W.classify(path, {})[0], "implemented")
        self.assertEqual(W.classify("/api/v2/news/companies/{companyCode}/cursor", {})[0], "candidate")

    def test_price_alert_probe_normalizes_to_catalog_template(self):
        self.assertEqual(
            W._probe_inventory_path("/api/v1/user-price-alimy/A005930"),
            "/api/v1/user-price-alimy/{stockCode}",
        )

    def test_sector_probe_normalizes_small_numeric_id_to_catalog_template(self):
        self.assertEqual(
            W._probe_inventory_path(
                "/api/v2/dashboard/wts/overview/tics/1/stocks"
            ),
            "/api/v2/dashboard/wts/overview/tics/{id}/stocks",
        )

    def test_earning_detail_probe_normalizes_to_bundle_template(self):
        self.assertEqual(
            W._probe_inventory_path(
                "/api/v1/earning-call/events/228692/info"
            ),
            "/api/v1/earning-call/events/{eventId}/info",
        )

    def test_research_probe_templates_do_not_duplicate_bundle_contracts(self):
        for concrete, template in [
            ("/api/v1/company-events/228692/transcripts/paragraph-inferences", "/api/v1/company-events/{eventId}/transcripts/paragraph-inferences"),
            ("/api/v2/company-events/228692/report", "/api/v2/company-events/{eventId}/report"),
            ("/api/v1/reasoning/indices/KGG01P/detail", "/api/v1/reasoning/indices/{indexCode}/detail"),
        ]:
            self.assertEqual(W._probe_inventory_path(W._normalize(concrete)), template)
            self.assertEqual(W.classify(template, {})[0], "implemented")
        self.assertNotEqual(W.classify("/api/v1/new-watchlists/recommend/tics", {})[0], "implemented")

    def test_diff_reports_build_and_chunk_changes(self):
        previous = {"build_id": "old", "build_ids": ["old", "rolling"], "chunk_count": 10}
        current = {
            "build_id": "new",
            "build_ids": ["new", "rolling"],
            "chunk_count": 11,
            "endpoints": {"/api/v1/new": {"status": "candidate"}},
        }
        diff = W.build_diff(previous, current, ["/api/v1/new"], [])
        self.assertTrue(diff["build_changed"])
        self.assertTrue(diff["chunk_count_changed"])
        self.assertEqual(diff["previous_build_id"], "old")
        self.assertEqual(diff["current_build_id"], "new")
        self.assertEqual(diff["previous_build_ids"], ["old", "rolling"])
        self.assertEqual(diff["current_build_ids"], ["new", "rolling"])
        self.assertEqual(diff["new_candidates"], ["/api/v1/new"])

    def test_diff_reports_method_changes(self):
        def catalog(**entries):
            return {"endpoints": {f"/api/v1/{k.replace('_', '-')}": v for k, v in entries.items()}}

        previous = catalog(
            mute={"method": "GET", "bundle_present": True},
            same={"method": "GET,POST", "bundle_present": True},
            unknown={"bundle_present": True},
            left_bundle={"method": "GET,POST", "bundle_present": True},
            gone={"method": "GET", "bundle_present": True},
        )
        current = catalog(
            mute={"method": "GET,POST", "bundle_present": True},
            same={"method": "POST,GET", "bundle_present": True},
            unknown={"method": "GET", "bundle_present": True},
            # 번들에서 사라지고 probe 메서드만 남은 것은 메서드 변경이 아니다.
            left_bundle={"method": "GET", "bundle_present": False, "sources": ["mts"]},
            mobile={"method": "POST", "bundle_present": False, "sources": ["mts"]},
        )
        previous["endpoints"]["/api/v1/mobile"] = {
            "method": "GET", "bundle_present": False, "sources": ["mts"]}
        diff = W.build_diff(previous, current, [], ["/api/v1/gone"])
        self.assertEqual(
            diff["method_changed"],
            [
                {"path": "/api/v1/mobile", "before": "GET", "after": "POST"},
                {"path": "/api/v1/mute", "before": "GET", "after": "GET,POST"},
            ],
        )

    def test_rolling_feature_snapshot_tracks_flags_routes_and_preserves_live_evidence(self):
        previous = {
            "paper-trading-us-options": {
                "live_observations": {"order_create": {"status": 200}},
                "implementation": {"cli": True},
                "promotion_review": {"status": "blocked", "blockers": ["init-500"]},
            }
        }
        paper = W.ROLLING_FEATURES["paper-trading-us-options"]
        paths = set(paper["critical_endpoints"][:-1])
        snapshot = W.rolling_feature_snapshot(
            paths,
            {"option.paper.wts.open": True},
            ["build-b", "build-a"],
            previous,
            "2026-09-03",
        )["paper-trading-us-options"]

        self.assertEqual(snapshot["lifecycle"], "rolling_out")
        self.assertTrue(snapshot["bundle_markers"]["option.paper.wts.open"])
        self.assertFalse(snapshot["critical_surface_complete"])
        self.assertEqual(snapshot["active_build_ids"], ["build-a", "build-b"])
        self.assertEqual(snapshot["live_observations"]["order_create"]["status"], 200)
        self.assertTrue(snapshot["implementation"]["cli"])
        self.assertEqual(snapshot["promotion_criteria"]["target"], "stable")
        self.assertEqual(snapshot["promotion_criteria"]["minimum_consecutive_builds"], 3)
        self.assertEqual(snapshot["promotion_review"]["status"], "blocked")

    def test_diff_reports_rolling_feature_contract_change(self):
        previous = {"rolling_features": {"paper": {
            "bundle_markers": {"flag": False},
            "endpoint_presence": {"/paper": False},
        }}}
        current = {"endpoints": {}, "rolling_features": {"paper": {
            "bundle_markers": {"flag": True},
            "endpoint_presence": {"/paper": True},
        }}}

        diff = W.build_diff(previous, current, [], [])

        self.assertTrue(diff["rolling_features_changed"])
        self.assertEqual(diff["rolling_feature_changes"], ["paper"])

    def test_root_build_rotation_does_not_change_same_active_build_set(self):
        previous = {"build_id": "build-a", "build_ids": ["build-a", "build-b"]}
        current = {"build_id": "build-b", "build_ids": ["build-b", "build-a"]}

        diff = W.build_diff(previous, current, [], [])

        self.assertFalse(diff["build_changed"])
        self.assertEqual(diff["previous_build_id"], "build-a")
        self.assertEqual(diff["current_build_id"], "build-b")

    def test_mass_inventory_shrink_is_rejected(self):
        self.assertTrue(W.suspicious_inventory_shrink(1112, 326))
        self.assertFalse(W.suspicious_inventory_shrink(1112, 1000))
        self.assertFalse(W.suspicious_inventory_shrink(0, 0))

    def test_smaller_chunk_walk_is_rejected_for_same_build(self):
        self.assertTrue(W.incomplete_unchanged_build("same", "same", 101, 77))
        self.assertTrue(W.incomplete_unchanged_build(["a", "b"], ["b", "a"], 101, 77))
        self.assertFalse(W.incomplete_unchanged_build("old", "new", 101, 77))
        self.assertFalse(W.incomplete_unchanged_build("same", "same", 77, 101))

    def test_fetch_retries_a_transient_failure(self):
        response = mock.Mock()
        response.headers = {}
        response.geturl.return_value = W.BASE + "/asset.js"
        response.read.side_effect = [b"ok", b""]
        with mock.patch.object(
            W.FETCH_OPENER,
            "open",
            side_effect=[OSError("transient"), response],
        ) as opener:
            self.assertEqual(W.fetch("/asset.js"), "ok")
        self.assertEqual(opener.call_count, 2)
        response.close.assert_called_once()

    def test_fetch_rejects_oversized_or_cross_origin_assets(self):
        oversized = mock.Mock()
        oversized.headers = {}
        oversized.geturl.return_value = W.BASE + "/asset.js"
        oversized.read.return_value = b"x" * (W.DISCOVERY_MAX_RESPONSE_BYTES + 1)
        with mock.patch.object(W.FETCH_OPENER, "open", return_value=oversized):
            with self.assertRaisesRegex(RuntimeError, "byte limit"):
                W.fetch("/asset.js")
        oversized.close.assert_called_once()

        for target in (
            "http://www.tossinvest.com/asset.js",
            "https://www.tossinvest.com:444/asset.js",
            "https://example.invalid/asset.js",
        ):
            with self.subTest(target=target):
                redirected = mock.Mock()
                redirected.geturl.return_value = target
                with mock.patch.object(W.FETCH_OPENER, "open", return_value=redirected):
                    with self.assertRaisesRegex(RuntimeError, "redirected WTS asset"):
                        W.fetch("/asset.js")
                redirected.close.assert_called_once()

    def test_redirect_handler_rejects_before_following_and_closes_response(self):
        handler = W.SameOriginRedirectHandler()
        request = W.urllib.request.Request(W.BASE + "/asset.js")
        response = mock.Mock()
        for target in (
            "http://www.tossinvest.com/next.js",
            "https://www.tossinvest.com:444/next.js",
            "https://example.invalid/next.js",
        ):
            with self.subTest(target=target):
                response.reset_mock()
                with self.assertRaisesRegex(RuntimeError, "outside"):
                    handler.redirect_request(request, response, 302, "found", {}, target)
                response.close.assert_called_once()

    def test_fetch_closes_redirect_body_unread_and_follows_bounded_same_origin_hop(self):
        redirected = mock.Mock()
        redirected.getcode.return_value = 302
        redirected.headers = {"Location": "/final.js"}
        final = mock.Mock()
        final.headers = {}
        final.getcode.return_value = 200
        final.geturl.return_value = W.BASE + "/final.js"
        final.read.side_effect = [b"ok", b""]
        with mock.patch.object(W.FETCH_OPENER, "open", side_effect=[redirected, final]) as opener:
            self.assertEqual(W.fetch("/asset.js"), "ok")
        self.assertEqual(opener.call_count, 2)
        redirected.read.assert_not_called()
        redirected.close.assert_called_once()
        final.close.assert_called_once()

    def test_guessed_route_distinguishes_not_found_from_transient_failure(self):
        missing = W.urllib.error.HTTPError(
            W.BASE + "/missing", 404, "not found", {}, None
        )
        with mock.patch.object(W.FETCH_OPENER, "open", side_effect=missing):
            self.assertIsNone(W.fetch_route("/missing"))

        with mock.patch.object(
            W.FETCH_OPENER, "open", side_effect=OSError("transient")
        ) as opener:
            with self.assertRaisesRegex(W.WTSFetchError, "after 3 attempts"):
                W.fetch_route("/sometimes")
        self.assertEqual(opener.call_count, 3)

    def test_total_discovery_byte_budget_fails_closed(self):
        budget = W.DiscoveryByteBudget(1)
        budget.reserve(1)
        with self.assertRaisesRegex(RuntimeError, "byte budget exceeded"):
            budget.reserve(1)
        self.assertEqual(budget.used, 2, "downloaded-byte budget must be monotonic after failure")

    def asset_response(self, payload, encoding):
        response = mock.Mock()
        response.getcode.return_value = 200
        response.geturl.return_value = W.BASE + "/asset.js"
        response.headers = {"Content-Encoding": encoding}
        response.read.side_effect = io.BytesIO(payload).read
        return response

    def test_gzip_and_identity_produce_the_same_endpoint_inventory(self):
        blob = triple("info", "GET", "/api/v1/example") + '// 한글'
        for encoding, payload in [("", blob.encode()), ("identity", blob.encode()),
                                  ("gzip", gzip.compress(blob.encode()))]:
            with self.subTest(encoding=encoding):
                response = self.asset_response(payload, encoding)
                with mock.patch.object(W.FETCH_OPENER, "open", return_value=response):
                    decoded = W.fetch("/asset.js", W.DiscoveryByteBudget())
                self.assertEqual(decoded, blob)
                self.assertEqual(W.derive_paths(decoded), W.derive_paths(blob))
                response.close.assert_called_once()

    def test_gzip_expansion_obeys_per_asset_and_shared_budgets(self):
        payload = gzip.compress(b"x" * 4096)
        for limit, budget, error in [
            (128, W.DiscoveryByteBudget(), "byte limit"),
            (8192, W.DiscoveryByteBudget(128), "byte budget exceeded"),
        ]:
            with self.subTest(error=error):
                response = self.asset_response(payload, "gzip")
                with mock.patch.object(W.FETCH_OPENER, "open", return_value=response), \
                     mock.patch.object(W, "DISCOVERY_MAX_RESPONSE_BYTES", limit):
                    with self.assertRaisesRegex(RuntimeError, error):
                        W.fetch("/asset.js", budget)
                response.close.assert_called_once()

    def test_corrupt_gzip_and_unsupported_encoding_fail_closed(self):
        compressed = gzip.compress(b"some bundle text")
        for payload in (b"not gzip", compressed[:-4], compressed[:-8] + b"bad crc!"):
            with self.subTest(payload=payload):
                responses = [self.asset_response(payload, "gzip") for _ in range(3)]
                with mock.patch.object(W.FETCH_OPENER, "open", side_effect=responses):
                    with self.assertRaises(W.WTSFetchError):
                        W.fetch("/asset.js")
                for response in responses:
                    response.close.assert_called_once()
        response = self.asset_response(b"opaque", "zstd")
        with mock.patch.object(W.FETCH_OPENER, "open", return_value=response):
            with self.assertRaisesRegex(RuntimeError, "unsupported WTS Content-Encoding"):
                W.fetch("/asset.js")
        response.read.assert_not_called()
        response.close.assert_called_once()
        # br is supported (the CDN forces it), but a corrupt body still fails
        # closed — with or without the decoder installed.
        response = self.asset_response(b"opaque", "br")
        with mock.patch.object(W.FETCH_OPENER, "open", return_value=response):
            with self.assertRaisesRegex(RuntimeError, "brotli"):
                W.fetch("/asset.js")
        response.close.assert_called_once()

    def test_search_and_sector_host_aliases_are_narrow(self):
        for path in ("/api/v2/search/stocks", "/api/v1/tics/all"):
            self.assertTrue(W.hosts_compatible(path, "wts-info-api", "wts-api"))
            self.assertTrue(W.hosts_compatible(path, "wts-api", "wts-info-api"))
            self.assertFalse(W.hosts_compatible(path, "wts-cert-api", "wts-api"))
            self.assertFalse(W.hosts_compatible(path + "/other", "wts-info-api", "wts-api"))

    def test_collect_paths_rejects_an_exhausted_chunk_fetch(self):
        root_chunk = "/assets/v2/_next/static/chunks/root.js"
        responses = {
            "/": '{"buildId":"build-a"}<script src="' + root_chunk + '">',
            "/assets/v2/_next/static/build-a/_buildManifest.js": '"chunks/root.js"',
            root_chunk: "",
        }

        with mock.patch.object(W, "fetch", side_effect=lambda path, *_args, **_kwargs: responses.get(path, "")):
            with self.assertRaisesRegex(RuntimeError, "required WTS assets.*root.js"):
                W.collect_paths()

    def test_collect_paths_follows_the_asset_prefix_the_html_declares(self):
        # 2026-11-07: Toss moved /assets/v2 → /assets/v3; a hard-coded prefix
        # found zero chunks and 404ed on the manifest.
        root_chunk = "/assets/v3/_next/static/chunks/root.js"
        page_chunk = "/assets/v3/_next/static/chunks/page.js"
        responses = {
            "/": '{"buildId":"build-a"}<script src="' + root_chunk + '">',
            "/assets/v3/_next/static/build-a/_buildManifest.js": '"chunks/page.js"',
            root_chunk: "root",
            page_chunk: "page",
        }
        requested = []

        def fake_fetch(path, *_args, **_kwargs):
            requested.append(path)
            return responses.get(path, "")

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
                mock.patch.object(W, "fetch_route", return_value=None), \
                mock.patch.object(W, "EXTRA_BASES", []):
            _, _, chunk_count, _, _ = W.collect_paths()
        self.assertIn("/assets/v3/_next/static/build-a/_buildManifest.js", requested)
        self.assertIn(page_chunk, requested)
        self.assertNotIn("/assets/v2/_next/static/build-a/_buildManifest.js", requested)
        self.assertEqual(chunk_count, 2)

    WWW_RUNTIME = (
        'c.u=e=>9797===e?"static/chunks/9797-6ac1.js":921===e?"static/chunks/3a12645b-400b.js":'
        '"static/chunks/"+(({727:"c736734c",3193:"WTS Tick Worker"})[e]||e)+"."+'
        '({150:"949c",727:"a08b",3193:"556a"})[e]+".js",c.miniCssF=e=>{}'
    )
    SERVICE_RUNTIME = (
        'c.u=function(c){return 6485===c?"static/chunks/6485-17a4.js":'
        '42234===c?"static/chunks/"+c+"-432b.js":'
        '"static/chunks/"+({18066:"de7980a5"}[c]||c)+"."+{404:"9695",18066:"927c"}[c]+".js"}'
    )

    def test_webpack_runtime_lists_every_lazy_chunk_form(self):
        self.assertEqual(
            W.lazy_chunks("/assets/v3/_next/static/chunks/webpack-1.js", self.WWW_RUNTIME),
            {"/assets/v3/_next/static/chunks/" + name for name in (
                "9797-6ac1.js", "3a12645b-400b.js", "150.949c.js",
                "c736734c.a08b.js", "WTS%20Tick%20Worker.556a.js",
            )},
        )
        self.assertEqual(
            W.lazy_chunks("/assets/v2/_next/static/chunks/webpack-1.js", self.SERVICE_RUNTIME),
            {"/assets/v2/_next/static/chunks/" + name for name in (
                "6485-17a4.js", "42234-432b.js", "404.9695.js", "de7980a5.927c.js",
            )},
        )
        self.assertEqual(W.lazy_chunks("/assets/v2/_next/static/chunks/page.js", "x"), set())

    def test_worker_bundles_carry_their_own_chunk_lists(self):
        # 워커 청크는 자체 미니 런타임을 싣는다. 별칭이 삼항식이고, 자식이 하나뿐이면
        # 목록 대신 상수 해시라 id 는 `r.e(<id>)` 호출에만 있다.
        base = "/assets/v3/_next/static/chunks/"
        self.assertEqual(
            W.lazy_chunks(base + "worker.1.js",
                          'r.u=e=>6593===e?"static/chunks/framework-117e.js":'
                          '"static/chunks/"+(7137===e?"5dc94bf1":e)+"."+({1578:"0354",7137:"cf44"})[e]+".js"'),
            {base + "framework-117e.js", base + "1578.0354.js", base + "5dc94bf1.cf44.js"},
        )
        self.assertEqual(
            W.lazy_chunks(base + "worker.2.js",
                          'r.u=e=>"static/chunks/"+e+".1f04.js";r.e(9338).then(r.bind(r,9338))'),
            {base + "9338.1f04.js"},
        )

    def test_webpack_runtime_format_change_fails_closed(self):
        with self.assertRaisesRegex(RuntimeError, "webpack chunk list"):
            W.lazy_chunks("/assets/v2/_next/static/chunks/webpack-1.js",
                          'c.u=e=>"static/chunks/"+names[e]+hashes[e]')

    def _collect_with_runtime(self, responses, runtime, manifest='""'):
        root = "/assets/v2/_next/static/chunks/webpack-1.js"
        responses = {
            "/": '{"buildId":"build-a"}<script src="' + root + '">',
            "/assets/v2/_next/static/build-a/_buildManifest.js": manifest,
            root: runtime,
            **{"/assets/v2/_next/static/chunks/" + k: v for k, v in responses.items()},
        }

        def fake_fetch(path, *_args, **_kwargs):
            if path not in responses:
                raise W.WTSFetchError(f"404 {path}", status=404)
            return responses[path]

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
                mock.patch.object(W, "EXTRA_BASES", []):
            return W.collect_paths()

    def test_collect_paths_reads_lazy_chunks_and_records_dead_ones(self):
        # 2026-12-27: service 의 webpack 목록에 실제로는 404 인 청크가 1개 있었다.
        _, _, chunk_count, paths, _ = self._collect_with_runtime({
            "6485-17a4.js": '"/api/v1/form-a"',
            "42234-432b.js": '"/api/v1/form-b"',
            "404.9695.js": '"/api/v1/form-c"',
        }, self.SERVICE_RUNTIME)
        self.assertEqual(paths, {"/api/v1/form-a", "/api/v1/form-b", "/api/v1/form-c"})
        self.assertEqual(chunk_count, 5)
        self.assertEqual(
            W._LAST_COLLECTION["lazy_chunks_404"],
            ["www:/assets/v2/_next/static/chunks/de7980a5.927c.js"],
        )

    def test_dead_chunk_tolerance_is_limited(self):
        # HTML·manifest 가 요구하는 청크는 404 를 허용하지 않는다.
        with self.assertRaisesRegex(W.WTSFetchError, "404 .*x.js"):
            self._collect_with_runtime({}, 'c.u=e=>1===e?"static/chunks/x.js":0', '"chunks/x.js"')
        many = ",".join(f'{i}:"dead"' for i in range(W.DISCOVERY_MAX_DEAD_LAZY_CHUNKS + 1))
        with self.assertRaisesRegex(RuntimeError, "lazy chunks"):
            self._collect_with_runtime({}, 'c.u=e=>"static/chunks/"+e+"."+{' + many + '}[e]+".js"')

    def test_brotli_assets_decode_within_the_same_limits(self):
        try:
            import brotli
        except ImportError:
            self.skipTest("brotli not installed")
        body = b'"chunks/page.js"' * 1000
        reader = W._BrotliReader(brotli.compress(body))
        self.assertEqual(W._read_asset_bytes(reader, "x.js", None), body)
        bomb = W._BrotliReader(brotli.compress(b"\0" * (W.DISCOVERY_MAX_RESPONSE_BYTES + 1)))
        with self.assertRaisesRegex(RuntimeError, "byte limit"):
            W._read_asset_bytes(bomb, "bomb.js", None)
        truncated = W._BrotliReader(brotli.compress(body)[:-4])
        with self.assertRaisesRegex(RuntimeError, "brotli"):
            W._read_asset_bytes(truncated, "cut.js", None)

    def test_collect_paths_rejects_root_without_build_identity(self):
        with mock.patch.object(W, "fetch", return_value='<script src="/assets/v2/_next/static/chunks/root.js">'):
            with self.assertRaisesRegex(RuntimeError, "missing buildId"):
                W.collect_paths()

    def test_build_identity_is_extracted_without_guessing(self):
        self.assertEqual(W._html_build_id('{"buildId":"new-build"}'), "new-build")
        self.assertEqual(W._html_build_id("<html></html>"), "")

    def test_collect_paths_merges_rolling_builds_and_second_pass_routes(self):
        root_chunk = "/assets/v2/_next/static/chunks/root.js"
        account_chunk = "/assets/v2/_next/static/chunks/account-a.js"
        calendar_chunk = "/assets/v2/_next/static/chunks/calendar-a.js"
        third_chunk = "/assets/v2/_next/static/chunks/third-c.js"
        base_a = "/assets/v2/_next/static/chunks/base-a.js"
        base_b = "/assets/v2/_next/static/chunks/base-b.js"
        base_c = "/assets/v2/_next/static/chunks/base-c.js"
        responses = {
            "/": '{"buildId":"build-b"}<script src="' + root_chunk + '">',
            "/assets/v2/_next/static/build-b/_buildManifest.js": '"chunks/base-b.js"',
            "/assets/v2/_next/static/build-a/_buildManifest.js": '"chunks/base-a.js"',
            "/assets/v2/_next/static/build-c/_buildManifest.js": '"chunks/base-c.js"',
            root_chunk: 'href:"/account"' + triple("info", "GET", "/api/v1/root"),
            "/account": '{"buildId":"build-a"}<script src="' + account_chunk + '">',
            account_chunk: triple("cert", "POST", "/api/v1/account-view"),
            base_a: 'href:"/calendar"' + triple("info", "GET", "/api/v1/build-a"),
            base_b: triple("info", "GET", "/api/v1/build-b"),
            "/calendar": '{"buildId":"build-c"}<script src="' + calendar_chunk + '">',
            calendar_chunk: triple("info", "GET", "/api/v1/calendar-view"),
            base_c: 'href:"/third"' + triple("info", "GET", "/api/v1/build-c"),
            "/third": '{"buildId":"build-c"}<script src="' + third_chunk + '">',
            third_chunk: triple("info", "GET", "/api/v1/third-view"),
        }
        fetched = []

        def fake_fetch(path, *_args, **_kwargs):
            fetched.append(path)
            return responses.get(path, "")

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
                mock.patch.object(W, "EXTRA_BASES", []):
            build_id, build_ids, chunk_count, paths, _ = W.collect_paths()

        self.assertEqual(build_id, "build-b")
        self.assertEqual(build_ids, ["build-a", "build-b", "build-c"])
        self.assertEqual(chunk_count, 7)
        self.assertIn("/calendar", fetched, "second-pass route HTML was not fetched")
        self.assertIn("/third", fetched, "fixed-point route HTML was not fetched")
        for path in (
            "/api/v1/root",
            "/api/v1/account-view",
            "/api/v1/build-a",
            "/api/v1/build-b",
            "/api/v1/calendar-view",
            "/api/v1/build-c",
            "/api/v1/third-view",
        ):
            self.assertIn(path, paths)

    def test_collect_paths_merges_extra_bases(self):
        # www 와 service 를 각자 origin 으로 크롤해 양쪽 엔드포인트를 한 blob 으로
        # 병합한다. mock fetch 는 collect_paths 가 베이스마다 설정하는 W.BASE 를 읽어
        # 어느 사이트를 흉내낼지 고른다.
        www_chunk = "/assets/v2/_next/static/chunks/www.js"
        svc_chunk = "/assets/v2/_next/static/chunks/svc.js"
        www = {
            "/": '{"buildId":"www-b"}<script src="' + www_chunk + '">',
            "/assets/v2/_next/static/www-b/_buildManifest.js": '""',
            www_chunk: triple("info", "GET", "/api/v1/www-only"),
        }
        svc = {
            "/": '{"buildId":"svc-b"}<script src="' + svc_chunk + '">',
            "/assets/v2/_next/static/svc-b/_buildManifest.js": '""',
            svc_chunk: triple("info", "GET", "/api/v1/svc-only"),
        }

        def fake_fetch(path, *_args, **_kwargs):
            # Exact-match the base (not a substring check) so this stays a clean
            # host comparison, not URL-substring sanitization.
            table = svc if W.BASE == "https://service.tossinvest.com" else www
            return table.get(path, "")

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
                mock.patch.object(W, "fetch_route", return_value=None), \
                mock.patch.object(W, "EXTRA_BASES", ["https://service.tossinvest.com"]):
            build_id, build_ids, chunk_count, paths, _ = W.collect_paths()

        self.assertEqual(build_id, "www-b", "primary build id is the first base")
        self.assertEqual(set(build_ids), {"www-b", "svc-b"})
        self.assertEqual(chunk_count, 2, "one chunk from each base, summed")
        self.assertIn("/api/v1/www-only", paths)
        self.assertIn("/api/v1/svc-only", paths)
        # 크롤 후 전역 BASE 는 원복돼야 한다(다른 테스트 오염 방지).
        self.assertEqual(W.BASE, "https://www.tossinvest.com")

    MTS_HTML = (
        '<script id="routes" type="application/json">[{"appName":"stocks","entryPatterns":["/indices/[code]"]}]</script>'
        '<script id="importmap-apps" type="application/json">{"imports":{'
        '"@mts-mf/stocks/application":"/assets/stocks/application-a.js",'
        '"/assets/stocks/chunk-old.js":"/assets/stocks/chunk-new.js",'
        '"@mts-mf/stocks/style":"/assets/stocks/style.css"}}</script>'
        '<script id="importmap-host" type="application/json">{"imports":{"@tossinvest/mts-auth":"/assets/host/auth.js"}}</script>'
        '<script type="module" crossorigin src="/assets/host/index.js"></script>'
    )

    def _collect_with_mts(self, mts, web_body, html=None):
        chunk = "/assets/v2/_next/static/chunks/www.js"
        web = {
            "/": '{"buildId":"www-b"}<script src="' + chunk + '">',
            "/assets/v2/_next/static/www-b/_buildManifest.js": '""',
            chunk: web_body,
        }
        table = {"/": html or self.MTS_HTML, "/assets/stocks/application-a.js": "x",
                 "/assets/stocks/chunk-new.js": "x", "/assets/host/auth.js": "x",
                 "/assets/host/index.js": "x", **mts}

        def fake_fetch(path, *_args, **_kwargs):
            source = table if W.BASE == W.MTS_BASE else web
            if path not in source:
                raise W.WTSFetchError(f"404 {path}", status=404)
            return source[path]

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
                mock.patch.object(W, "EXTRA_BASES", [W.MTS_BASE]):
            return W.collect_paths()

    def test_mts_import_map_adds_mobile_only_paths_with_their_own_hosts(self):
        build_id, build_ids, chunk_count, paths, meta = self._collect_with_mts({
            "/assets/stocks/application-a.js":
                "n({host:`cert`,method:`POST`,path:`/api/v1/mobile/[code]/order`})"
                "n({host:`launcher`,method:`GET`,path:`/api/v1/mobile-home`})"
                "n({host:`cert`,method:`POST`,path:`/api/v1/mobile/test/reset`})",
            # 웹에도 있는 경로는 자리표시자 이름이 달라도 웹 사실을 유지한다.
            "/assets/stocks/chunk-new.js":
                "n({host:`cert`,method:`POST`,path:`/api/v1/shared/[mobileCode]`})"
                "get(`/api/v1/shared/${e}`)",
        }, triple("info", "GET", "/api/v1/shared/[code]"))

        self.assertEqual(build_id, "www-b")
        mts_build = next(b for b in build_ids if b.startswith("mts-"))
        self.assertRegex(mts_build, W.BUILD_ID_RE)
        self.assertEqual(chunk_count, 5)
        self.assertEqual(paths, {
            "/api/v1/shared/{code}", "/api/v1/mobile/{code}/order", "/api/v1/mobile-home",
        })
        self.assertEqual(meta["/api/v1/shared/{code}"], {"method": "GET", "host": "wts-info-api"})
        self.assertEqual(meta["/api/v1/mobile/{code}/order"], {"method": "POST", "host": "cert-api"})
        self.assertEqual(meta["/api/v1/mobile-home"], {"method": "GET", "host": "api"})
        sources = W._LAST_COLLECTION["path_sources"]
        self.assertEqual(sources["/api/v1/shared/{code}"], ["mts", "www"])
        self.assertEqual(sources["/api/v1/mobile-home"], ["mts"])

    def test_mts_concrete_form_of_a_curated_template_is_not_a_new_path(self):
        template = "/api/v3/my-assets/transactions/markets/{market}"
        self.assertIn(template, W.CURATED_CONTRACTS)
        web = {"/api/v2/stock-infos/{code}"}
        only, _ = W._merge_mts_paths(web, {}, {
            "/api/v3/my-assets/transactions/markets/kr",
            # 번들 템플릿과는 겹쳐 보여도 별개 API 일 수 있어 남긴다.
            "/api/v2/stock-infos/ranking",
        }, {})
        self.assertEqual(only, {"/api/v2/stock-infos/ranking"})

    def test_mts_structure_change_fails_closed(self):
        with self.assertRaisesRegex(RuntimeError, "importmap-apps"):
            self._collect_with_mts({}, "x", html="<html></html>")
        with self.assertRaisesRegex(RuntimeError, "outside /assets/"):
            self._collect_with_mts({}, "x", html=self.MTS_HTML.replace(
                "/assets/host/auth.js", "https://cdn.example.com/auth.js"))

    def test_discovery_budget_fails_closed_with_frontier_counts(self):
        with self.assertRaisesRegex(RuntimeError, r"routes=2001>2000"):
            W._check_discovery_budget(set(), set(), set(range(2001)))

    def test_kyc_is_excluded(self):
        status, reason = W.classify("/api/v1/kyc/status", {})
        self.assertEqual(status, "excluded")
        self.assertTrue(reason)

    def test_auth_plumbing_is_excluded(self):
        # 인증 plumbing 29건이 통째로 candidate 로 새던 것을 막은 패턴.
        status, _ = W.classify("/api/v1/common/auth/sms/verify", {})
        self.assertEqual(status, "excluded")

    def test_plural_accounts_namespace_is_excluded(self):
        # 단수 account/ 만 걸러내고 있어 복수형 40여건이 새고 있었다.
        status, _ = W.classify("/api/v1/accounts/fatca", {})
        self.assertEqual(status, "excluded")

    def test_sensitive_account_admin_and_auth_paths_are_excluded(self):
        for path in [
            "/api/v1/accounts/ssn-verification/check",
            "/api/v1/accounts/ssn-verification/mark-ssn-verified",
            "/api/v2/accounts/close/password",
            "/api/v3/accounts/close",
            "/api/v3/accounts/close/pre-check",
            "/api/v1/session/refresh",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "excluded")

    def test_legal_and_feedback_plumbing_is_excluded(self):
        for path in [
            "/api/v1/portal/agreement-modules/{moduleCode}",
            "/api/v1/nova-feedback/user-feedbacks",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertEqual(status, "excluded")

    def test_unknown_path_is_candidate(self):
        status, _ = W.classify("/api/v1/brand-new-thing", {})
        self.assertEqual(status, "candidate")

    def test_order_history_versions_and_siblings_require_their_own_implementation(self):
        for path in [
            "/api/v1/trading/orders/histories/all/pending",
            "/api/v2/trading/my-orders/markets/kr/by-date/completed",
            "/api/v2/trading/my-orders/markets/us/by-date/completed",
            "/api/v2/trading/my-orders/markets/{market}/by-date/completed",
            "/api/v2/trading/my-orders/markets/{param}/by-date/completed",
            "/api/v3/trading/my-orders/completed",
        ]:
            with self.subTest(path=path):
                self.assertEqual(W.classify(path, {})[0], "implemented")

        for path in [
            "/api/v2/trading/orders/histories/all/pending",
            "/api/v1/trading/orders/histories/all/pending/summary",
            "/api/v3/trading/my-orders/markets/us/by-date/completed",
            "/api/v2/trading/my-orders/markets/us-opt/by-date/completed",
            "/api/v2/trading/my-orders/markets/us-opt/pending/instruments",
            "/api/v2/trading/my-orders/markets/{market}/pending",
            "/api/v2/trading/my-orders/markets/{market}/order-details/{orderDate}/{orderNo}",
            "/api/v2/trading/my-orders/markets/{market}/preorder-details/{orderDate}/{orderNo}",
        ]:
            with self.subTest(path=path):
                self.assertEqual(W.classify(path, {})[0], "candidate")

    def test_completed_order_client_contract_survives_bundle_route_changes(self):
        path = "/api/v2/trading/my-orders/markets/{market}/by-date/completed"
        new_path = "/api/v4/trading/my-orders/completed"
        with tempfile.TemporaryDirectory() as directory:
            catalog_path = os.path.join(directory, "catalog.json")
            # A future UI bundle contains only v4; tossctl still calls v2/v3.
            with mock.patch.object(W, "CATALOG", catalog_path), \
                 mock.patch.object(W, "collect_paths", return_value=(
                     "new-build", ["new-build"], 1, {new_path}, {},
                 )), \
                 mock.patch.object(W, "discover_go_probes", return_value=[]), \
                 mock.patch.dict(os.environ, {"WTS_DIFF_OUT": ""}), \
                 mock.patch("builtins.print"):
                self.assertEqual(W.main(), 0)
            with open(catalog_path, encoding="utf-8") as source:
                endpoints = json.load(source)["endpoints"]

        self.assertEqual(endpoints[new_path]["status"], "candidate")
        self.assertEqual(endpoints[path]["status"], "implemented")
        self.assertEqual(endpoints[path]["method"], "GET")
        self.assertEqual(endpoints[path]["host"], "wts-cert-api")
        self.assertEqual(endpoints[path]["evidence"], "partial")

    def test_product_price_probe_preserves_contract_missing_from_bundle(self):
        path = "/api/v1/product/stock-prices"
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        probes = W.discover_go_probes(repo)
        self.assertTrue(any(p["name"] == "quote-product-prices" for p in probes))
        with tempfile.TemporaryDirectory() as directory:
            catalog_path = os.path.join(directory, "catalog.json")
            prior = {"endpoints": {path: {
                "status": "implemented", "first_seen": "2026-06-19",
                "observed": {"method": "GET", "host": "wts-info-api"},
            }}}
            with open(catalog_path, "w", encoding="utf-8") as out:
                json.dump(prior, out)
            with mock.patch.object(W, "CATALOG", catalog_path), \
                 mock.patch.object(W, "collect_paths", return_value=(
                     "new-build", ["new-build"], 1, {"/api/v1/example"}, {},
                 )), \
                 mock.patch.object(W, "discover_go_probes", return_value=probes), \
                 mock.patch.dict(os.environ, {"WTS_DIFF_OUT": ""}), \
                 mock.patch("builtins.print"):
                self.assertEqual(W.main(), 0)
            with open(catalog_path, encoding="utf-8") as source:
                endpoints = json.load(source)["endpoints"]
        self.assertEqual(endpoints[path]["status"], "implemented")
        self.assertEqual(endpoints[path]["method"], "GET")
        self.assertEqual(endpoints[path]["host"], "wts-info-api")
        self.assertEqual(endpoints[path]["first_seen"], "2026-06-19")
        self.assertEqual(endpoints[path]["observed"], prior["endpoints"][path]["observed"])

    def test_implemented_patterns_are_not_over_broad(self):
        # exchange 계열 패턴이 접두사라서 부르지도 않는 형제 경로까지
        # implemented 로 잡던 것을 정확 경로로 좁혔다.
        for path in [
            "/api/v1/exchange/usd/base-exchange-rate/{date}",
            "/api/v1/exchange/current-quote",
            "/api/v1/exchange/current-quote/for-sell",
        ]:
            with self.subTest(path=path):
                status, _ = W.classify(path, {})
                self.assertNotEqual(status, "implemented", f"{path} 는 호출하지 않는다")

    def test_catalog_summary_counts_match_endpoint_entries(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        with open(os.path.join(repo, W.CATALOG), encoding="utf-8") as source:
            catalog = json.load(source)
        endpoints = catalog["endpoints"]
        status_counts = {
            status: sum(entry.get("status") == status for entry in endpoints.values())
            for status in ("implemented", "candidate", "excluded")
        }
        self.assertEqual(catalog["total"], len(endpoints))
        for status, count in status_counts.items():
            self.assertEqual(catalog["counts"][status], count, status)
        self.assertEqual(
            catalog["counts"]["candidate_next"],
            sum(
                entry.get("status") == "candidate" and entry.get("priority") == "next"
                for entry in endpoints.values()
            ),
        )
        self.assertEqual(
            catalog["counts"]["meaningful"],
            status_counts["implemented"] + status_counts["candidate"],
        )

    def test_every_production_go_endpoint_is_owned_by_the_inventory(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        exposures = W.discover_go_exposures(repo)
        unowned = {
            path: sources
            for path, sources in exposures.items()
            if W.classify(path, {})[0] != "implemented"
        }
        self.assertFalse(
            unowned,
            "production Go paths must be classified as implemented; otherwise the "
            f"weekly refresh can silently reverse ownership: {unowned}",
        )

    def test_production_interest_endpoint_composed_from_constant_is_discovered(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        exposures = W.discover_go_exposures(repo)
        self.assertIn(
            "/api/v1/interest/accounts/annual/history/by-payment-date",
            exposures,
            "the scanner must resolve string constants passed through fmt.Sprintf",
        )
        self.assertIn(
            "/api/v1/interest/accounts/annual/history/years",
            exposures,
        )
        self.assertNotIn(
            "/api/v1/interest/accounts/annual/history",
            exposures,
            "a composition-only prefix must not be reported as a callable endpoint",
        )

    def test_production_dividend_endpoint_variants_are_discovered(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        exposures = W.discover_go_exposures(repo)
        self.assertIn("/api/v1/dividends/accounts/annual/history", exposures)
        self.assertIn(
            "/api/v1/dividends/accounts/annual/history/by-payment-date",
            exposures,
            "conditional endpoint variants must remain explicit inventory facts",
        )

    def test_production_watchlist_item_variants_are_finite(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        exposures = W.discover_go_exposures(repo)
        self.assertIn("/api/v1/new-watchlists/items", exposures)
        self.assertIn("/api/v1/new-watchlists/items/remove", exposures)
        self.assertNotIn(
            "/api/v1/new-watchlists{param}",
            exposures,
            "a finite helper endpoint set must not collapse into a fictitious wildcard path",
        )

    def test_probe_host_and_method_match_known_inventory_facts(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        probes = W.discover_go_probes(repo)
        with open(os.path.join(repo, W.CATALOG), encoding="utf-8") as source:
            endpoints = json.load(source)["endpoints"]

        mismatches = W.probe_inventory_mismatches(probes, endpoints)
        self.assertFalse(mismatches, f"probe/catalog drift: {mismatches}")

    def test_probe_inventory_mismatches_fail_closed(self):
        probes = [
            {"name": "missing", "path": "/api/v1/missing", "host": "wts-api", "method": "GET"},
            {"name": "host", "path": "/api/v1/host", "host": "wts-info-api", "method": "GET"},
            {"name": "method", "path": "/api/v1/method", "host": "wts-api", "method": "POST"},
            {"name": "facts", "path": "/api/v1/facts", "host": "wts-api", "method": "GET"},
        ]
        endpoints = {
            "/api/v1/host": {"host": "wts-api", "method": "GET"},
            "/api/v1/method": {"host": "wts-api", "method": "GET"},
            "/api/v1/facts": {"status": "implemented"},
        }
        got = W.probe_inventory_mismatches(probes, endpoints)
        self.assertEqual(
            [item[1] for item in got],
            ["inventory", "host", "method", "host", "method"],
        )

    def test_go_wts_source_manifest_covers_current_endpoint_owners(self):
        self.assertEqual(
            set(W.GO_WTS_SOURCE_ROOTS),
            {
                "internal/client",
                "internal/push",
                "internal/monitor",
                "internal/ops/wts_operations.go",
                "internal/ops/research_operations.go",
            },
        )

    def test_discover_go_exposures_includes_raw_string_literals(self):
        with tempfile.TemporaryDirectory() as repo:
            prepare_inventory_fixture(repo)
            target = os.path.join(repo, "internal", "client")
            with open(os.path.join(target, "example.go"), "w", encoding="utf-8") as out:
                out.write('package client\nconst endpoint = `/api/v1/raw-path`\n')
            got = W.discover_go_exposures(repo)
            self.assertIn("/api/v1/raw-path", got)

    def test_discover_go_exposures_uses_literals_embedded_in_templates_and_all_wts_packages(self):
        with tempfile.TemporaryDirectory() as repo:
            prepare_inventory_fixture(repo)
            client = os.path.join(repo, "internal", "client")
            push = os.path.join(repo, "internal", "push")
            with open(os.path.join(client, "trading.go"), "w", encoding="utf-8") as out:
                out.write(
                    'package client\nimport "fmt"\n'
                    'func f(base, id, query string) string { return fmt.Sprintf('
                    '"%s/api/v3/trading/order/%s/available-actions?%s", base, id, query) }\n'
                    'func g(base, code string) string { return base + '
                    '"/api/v1/growth/autotrade/plan/stock/" + code }\n'
                )
            with open(os.path.join(push, "listen.go"), "w", encoding="utf-8") as out:
                out.write(
                    'package push\nconst endpoint = '
                    '"https://sse-message.tossinvest.com/api/v1/wts-notification"\n'
                )

            got = W.discover_go_exposures(repo)
            self.assertIn("/api/v3/trading/order/{param}/available-actions", got)
            self.assertIn("/api/v1/growth/autotrade/plan/stock/{param}", got)
            self.assertIn("/api/v1/wts-notification", got)
            self.assertEqual(
                W.classify("/api/v1/growth/autotrade/plan/stock/{param}", {})[0],
                "implemented",
            )

    def test_discover_go_exposures_resolves_string_constants_in_sprintf(self):
        with tempfile.TemporaryDirectory() as repo:
            prepare_inventory_fixture(repo)
            client = os.path.join(repo, "internal", "client")
            with open(os.path.join(client, "interest.go"), "w", encoding="utf-8") as out:
                out.write(
                    'package client\nimport "fmt"\n'
                    'const basePath = "/api/v1/interest/accounts/annual/history"\n'
                    'func f(base string, year int) string { return fmt.Sprintf('
                    '"%s%s/by-payment-date?year=%d", base, basePath, year) }\n'
                )

            got = W.discover_go_exposures(repo)
            self.assertIn(
                "/api/v1/interest/accounts/annual/history/by-payment-date",
                got,
            )

    def test_discover_go_exposures_fails_when_a_configured_root_is_missing(self):
        with tempfile.TemporaryDirectory() as repo:
            prepare_inventory_fixture(repo)
            os.rmdir(os.path.join(repo, "internal", "monitor"))
            with self.assertRaisesRegex(RuntimeError, "internal/monitor"):
                W.discover_go_exposures(repo)

    def test_discover_go_probes_includes_shared_and_hand_listed_probes(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        probes = W.discover_go_probes(repo)
        names = {probe["name"] for probe in probes}
        self.assertEqual(len(probes), len(names), "runtime probe names must be unique")
        self.assertTrue(
            {
                "account-list",
                "quote-stock-infos",
                "quote-trades",
                "quote-orderbook",
                "quote-price-limits",
                "market-trading-hours",
            }.issubset(names),
            f"hand-listed runtime probes are missing from discovery: {names}",
        )

    def test_probe_inventory_path_templates_fixed_symbols(self):
        self.assertEqual(
            W._probe_inventory_path("/api/v2/stock-prices/A005930/ticks"),
            "/api/v2/stock-prices/{code}/ticks",
        )
        self.assertEqual(
            W._probe_inventory_path("/api/v2/stock-infos/A005930"),
            "/api/v2/stock-infos/{code}",
        )
        self.assertEqual(
            W._probe_inventory_path("/api/v2/index-infos/KGG01P"),
            "/api/v2/index-infos/{code}",
        )
        self.assertEqual(
            W._probe_inventory_path("/api/v4/calendar/monthly/2026-09"),
            "/api/v4/calendar/monthly/{month}",
        )

    def test_transaction_probes_share_the_existing_client_contract(self):
        path = "/api/v3/my-assets/transactions/markets/{market}"
        contract = W.CURATED_CONTRACTS[path]
        probes = []
        for market in ("kr", "us"):
            concrete = f"/api/v3/my-assets/transactions/markets/{market}"
            self.assertEqual(W._probe_inventory_path(concrete), path)
            probes.append({"name": market, "path": concrete, "method": "GET", "host": "wts-api"})
        self.assertEqual(W.probe_inventory_mismatches(probes, {path: contract}), [])
        overview = "/api/v3/my-assets/transactions/markets/kr/overview"
        self.assertEqual(W._probe_inventory_path(overview), overview)
        self.assertIsNone(W.find_inventory_entry({path: contract}, overview))

    def test_known_host_aliases_are_exact_and_path_scoped(self):
        path = "/api/v1/earning-call/home"
        self.assertTrue(W.hosts_compatible(path, "wts-cert-api", "wts-info-api"))
        self.assertFalse(W.hosts_compatible(path, "wts-api", "wts-info-api"))
        self.assertFalse(W.hosts_compatible("/api/v1/other", "wts-cert-api", "wts-info-api"))

    def test_inventory_lookup_does_not_inherit_concrete_parent(self):
        endpoints = {
            "/api/v1/foo": {"status": "implemented", "host": "wts-api", "method": "GET"},
            "/api/v1/items/{id}": {"status": "implemented", "host": "wts-api", "method": "GET"},
        }
        self.assertIsNone(W.find_inventory_entry(endpoints, "/api/v1/foo/typo"))
        self.assertEqual(
            W.find_inventory_entry(endpoints, "/api/v1/items/42"),
            endpoints["/api/v1/items/{id}"],
        )


class TestLegacyKey(unittest.TestCase):
    def test_strips_from_first_placeholder(self):
        self.assertEqual(
            W._legacy_key("/api/v1/profit/{profitType}/{key}"), "/api/v1/profit"
        )

    def test_path_without_placeholder_is_unchanged(self):
        self.assertEqual(W._legacy_key("/api/v1/account/list"), "/api/v1/account/list")


class TestEvidenceAndProvenance(unittest.TestCase):
    def test_html_build_id_rejects_newlines_and_injection_chars_fail_closed(self):
        for bad in (
            '{"buildId":"abc\\nevil=1"}',
            '{"buildId":"abc\nevil=1"}',
            '{"buildId":"bad;rm -rf"}',
            '{"buildId":"bad`id`"}',
            '{"buildId":"ab"}',
            '{"buildId":"' + "a" * 129 + '"}',
        ):
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    W._html_build_id(bad)

        self.assertEqual(W._html_build_id('{"buildId":"d0dPhSQXEusbDHymSA562"}'), "d0dPhSQXEusbDHymSA562")
        self.assertEqual(W._html_build_id('{"buildId":"build-2026.12_01"}'), "build-2026.12_01")

    def test_probe_and_curated_backed_implemented_drop_is_not_masked(self):
        import auto_dev_precheck as P
        import evidence_bundle as E

        probed_path = "/api/v1/account/list"
        kept_path = "/api/v1/market/kept-example"
        with tempfile.TemporaryDirectory() as directory:
            catalog_path = os.path.join(directory, "catalog.json")
            diff_path = os.path.join(directory, "diff.json")
            ev_dir = os.path.join(directory, "evidence")
            prior = {
                "build_id": "old-build",
                "build_ids": ["old-build"],
                "chunk_count": 1,
                "endpoints": {
                    probed_path: {
                        "status": "implemented",
                        "bundle_present": True,
                        "first_seen": "2026-06-01",
                    },
                    kept_path: {
                        "status": "candidate",
                        "bundle_present": True,
                        "first_seen": "2026-06-01",
                    },
                },
            }
            with open(catalog_path, "w", encoding="utf-8") as out:
                json.dump(prior, out)

            # New bundle no longer contains probed_path, even though runtime
            # probes still keep it in the catalog for host/method checks.
            probes = [{"name": "account-list", "path": probed_path, "method": "GET", "host": "wts-api"}]
            with mock.patch.object(W, "CATALOG", catalog_path), \
                 mock.patch.object(W, "collect_paths", return_value=(
                     "new-build", ["new-build"], 1, {kept_path}, {kept_path: {"method": "GET", "host": "wts-info-api"}},
                 )), \
                 mock.patch.object(W, "discover_go_probes", return_value=probes), \
                 mock.patch.dict(os.environ, {"WTS_DIFF_OUT": diff_path, "WTS_DATE": "2026-12-16"}), \
                 mock.patch("builtins.print"):
                self.assertEqual(W.main(["--evidence-dir", ev_dir]), 0)

            with open(catalog_path, encoding="utf-8") as fh:
                current = json.load(fh)
            with open(diff_path, encoding="utf-8") as fh:
                diff = json.load(fh)

            # Retained in endpoints for host/method checks, but flagged as absent from bundle.
            self.assertIn(probed_path, current["endpoints"])
            self.assertFalse(current["endpoints"][probed_path]["bundle_present"])
            self.assertEqual(current["endpoints"][probed_path]["sources"], ["probe"])
            self.assertEqual(current["endpoints"][probed_path]["extraction"], "probe")
            self.assertTrue(current["endpoints"][kept_path]["bundle_present"])
            self.assertEqual(current["endpoints"][kept_path]["extraction"], "triple")

            # Unmasked in build_diff and auto_dev_precheck!
            self.assertEqual(diff["bundle_removed_implemented"], [probed_path])
            self.assertEqual(
                P.removed_implemented(prior["endpoints"], current["endpoints"]),
                [probed_path],
            )
            self.assertIn("evidence_run", current)
            self.assertEqual(current["evidence_run"]["derived"]["bundle_removed_implemented_count"], 1)

            ok, errors = E.verify_manifest(ev_dir)
            self.assertTrue(ok, errors)
            self.assertTrue(os.path.isfile(os.path.join(ev_dir, "observations.json")))
            self.assertTrue(os.path.isfile(os.path.join(ev_dir, "limitations.json")))

    def test_path_left_only_in_mts_is_still_a_web_removal(self):
        # mts 는 다른 호스트를 부른다. 거기 남아 있어도 tossctl 이 쓰는 웹 경로는 사라진 것이다.
        gone, web, mobile = "/api/v1/account/list", "/api/v1/web-only", "/api/v1/mobile-only"
        with tempfile.TemporaryDirectory() as directory:
            catalog_path = os.path.join(directory, "catalog.json")
            with open(catalog_path, "w", encoding="utf-8") as out:
                json.dump({"build_id": "old", "endpoints": {
                    gone: {"status": "implemented", "bundle_present": True}}}, out)
            diff_path = os.path.join(directory, "diff.json")

            def fake_collect():
                paths = {gone, web, mobile}
                W._LAST_COLLECTION = W._fallback_collection(paths, set(), "b", ["b"], 1)
                W._LAST_COLLECTION["path_sources"] = {gone: ["mts"], web: ["www"], mobile: ["mts"]}
                return "b", ["b", "mts-0123456789ab"], 1, set(paths), {}

            with mock.patch.object(W, "CATALOG", catalog_path), \
                 mock.patch.object(W, "collect_paths", side_effect=fake_collect), \
                 mock.patch.object(W, "discover_go_probes", return_value=[]), \
                 mock.patch.dict(os.environ, {"WTS_DIFF_OUT": diff_path}), \
                 mock.patch("builtins.print"):
                self.assertEqual(W.main([]), 0)
            with open(catalog_path, encoding="utf-8") as fh:
                current = json.load(fh)
            with open(diff_path, encoding="utf-8") as fh:
                diff = json.load(fh)

        self.assertEqual(diff["bundle_removed_implemented"], [gone])
        self.assertTrue(current["endpoints"][web]["bundle_present"])
        self.assertFalse(current["endpoints"][mobile]["bundle_present"])
        self.assertEqual(current["endpoints"][mobile]["sources"], ["mts"])
        self.assertEqual(current["endpoints"][mobile]["extraction"], "regex")
        # 모의투자 승격 심사는 WTS 빌드 연속성만 센다.
        rollout = current["rolling_features"]["paper-trading-us-options"]
        self.assertEqual(rollout["active_build_ids"], ["b"])

    def test_evidence_dir_refuses_tracked_repository_directory(self):
        repo = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
        tracked = os.path.join(repo, "docs", "not-allowed-evidence")
        with mock.patch("sys.stderr", io.StringIO()):
            rc = W.main(["--evidence-dir", tracked])
        self.assertEqual(rc, 2)
        self.assertFalse(os.path.exists(tracked))

    def test_rolling_feature_accumulates_consecutive_builds_capped_at_ten(self):
        paper = W.ROLLING_FEATURES["paper-trading-us-options"]
        all_paths = set(paper["critical_endpoints"])
        prev = {}
        for i in range(1, 13):
            snap = W.rolling_feature_snapshot(
                all_paths,
                {"option.paper.wts.open": True},
                [f"build-{i:02d}"],
                prev,
                f"2026-12-{i:02d}",
            )
            prev = snap
        # Repeating the latest build must not duplicate or push older entries out.
        snap_repeat = W.rolling_feature_snapshot(
            all_paths,
            {"option.paper.wts.open": True},
            ["build-12"],
            prev,
            "2026-12-13",
        )
        history = snap_repeat["paper-trading-us-options"]["consecutive_builds"]
        self.assertEqual(len(history), 10)
        self.assertEqual([item["build_id"] for item in history], [f"build-{i:02d}" for i in range(3, 13)])
        self.assertTrue(all(item["critical_surface_complete"] for item in history))

    def test_collect_paths_records_sources_404_limitations_and_deterministic_corpus_hash(self):
        www_chunk = "/assets/v3/_next/static/chunks/www.js"
        svc_chunk = "/assets/v3/_next/static/chunks/svc.js"
        www = {
            "/": '{"buildId":"www-build-1"}<script src="' + www_chunk + '">',
            "/assets/v3/_next/static/www-build-1/_buildManifest.js": '""',
            www_chunk: 'href:"/missing-route"' + triple("info", "GET", "/api/v1/shared") + '"/api/v1/regex-only"',
        }
        svc = {
            "/": '{"buildId":"svc-build-1"}<script src="' + svc_chunk + '">',
            "/assets/v3/_next/static/svc-build-1/_buildManifest.js": '""',
            svc_chunk: triple("cert", "POST", "/api/v1/shared") + triple("cert", "GET", "/api/v1/svc-only"),
        }

        def fake_fetch(path, *_args, **_kwargs):
            table = svc if W.BASE == "https://service.tossinvest.com" else www
            if path not in table:
                raise W.WTSFetchError(f"404 {path}", status=404)
            return table[path]

        with mock.patch.object(W, "fetch", side_effect=fake_fetch), \
             mock.patch.object(W, "EXTRA_BASES", ["https://service.tossinvest.com"]):
            W.collect_paths()
            first = dict(W._LAST_COLLECTION)
            W.collect_paths()
            second = dict(W._LAST_COLLECTION)

        self.assertEqual(first["corpus_sha256"], second["corpus_sha256"])
        self.assertEqual(len(first["corpus_sha256"]), 64)
        self.assertEqual(first["path_sources"]["/api/v1/shared"], ["service", "www"])
        self.assertEqual(first["path_sources"]["/api/v1/svc-only"], ["service"])
        self.assertIn("/api/v1/regex-only", first["regex_only_paths"])
        self.assertIn("www:/missing-route", first["routes_404"])


if __name__ == "__main__":
    unittest.main()
