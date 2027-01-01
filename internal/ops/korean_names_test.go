package ops

import (
	"slices"
	"testing"

	"github.com/JungHoonGhae/tossinvest-cli/internal/featuregate"
)

// koreanNames lists what a Korean user would call each operation. A new
// operation must add its own names here.
var koreanNames = map[string][]string{
	"account_access_status":        {"최근 로그인", "사고 계좌"},
	"account_commission":           {"내 수수료", "계좌 수수료"},
	"account_detail":               {"계좌 상세", "출금 가능 금액"},
	"account_interest":             {"예탁금 이자", "예탁금 이용료"},
	"account_overview":             {"전체 계좌", "자녀 계좌"},
	"account_receivable":           {"미수금", "반대매매"},
	"account_summary":              {"계좌 요약", "총 자산", "예수금"},
	"accounts":                     {"계좌 목록", "내 계좌"},
	"accumulation_funding_status":  {"주식모으기 출금 계좌", "오픈뱅킹"},
	"accumulation_plans":           {"주식 모으기", "적립식 투자", "자동 매수"},
	"accumulation_status":          {"주식 모으기 상태", "주식 모으기"},
	"ai_signal_detail":             {"AI 시그널 상세"},
	"ai_signals":                   {"AI 시그널", "AI 신호"},
	"auth_status":                  {"로그인 상태", "연결 상태", "세션 만료"},
	"auto_trades":                  {"자동 매매", "자동 주문", "손절"},
	"buying_power":                 {"매수 가능 금액", "주문 가능 금액", "예수금"},
	"cancel_all_paper_orders":      {"모의투자 전체 취소", "모의투자 주문 모두 취소"},
	"cancel_conditional_order":     {"조건주문 취소"},
	"cancel_order":                 {"주문 취소"},
	"cancel_paper_order":           {"모의투자 주문 취소"},
	"candles":                      {"캔들", "일봉 차트", "과거 주가"},
	"commissions":                  {"수수료", "종목별 수수료"},
	"community_boards":             {"커뮤니티 게시판", "종목 토론방"},
	"community_rankings":           {"커뮤니티 순위", "인플루언서"},
	"completed_orders":             {"체결 내역", "완료된 주문", "지난 주문"},
	"conditional_order":            {"조건주문 상세", "조건주문 조회"},
	"conditional_orders":           {"조건 주문 목록", "조건주문 조회"},
	"deposit_paper_cash":           {"모의투자 입금", "모의투자 충전"},
	"dividends":                    {"배당금", "배당 내역"},
	"earning_call_detail":          {"어닝콜 상세"},
	"earning_call_report":          {"실적 분석", "어닝콜 리포트"},
	"earning_call_transcript":      {"어닝콜 녹취록", "어닝콜 번역"},
	"earning_calls":                {"어닝콜 일정", "실적 발표"},
	"earnings_major":               {"주요 기업 실적 발표", "주요 어닝콜"},
	"exchange_rate":                {"환율", "환율 조회"},
	"get_paper_trading_status":     {"모의투자 상태", "모의투자 잔고"},
	"hidden_holding_hide":          {"종목 숨기기"},
	"hidden_holding_show":          {"숨김 해제", "숨긴 종목 다시 보기"},
	"hidden_holdings":              {"숨긴 종목", "숨김 종목"},
	"history_compare":              {"보유 종목 비교", "보유종목 변화"},
	"history_list":                 {"저장 기록 목록", "저장된 기록"},
	"history_positions":            {"저장된 보유 종목", "과거 보유 종목"},
	"history_sync":                 {"기록 저장", "로컬 동기화"},
	"history_transactions":         {"저장된 거래 내역", "과거 거래 내역"},
	"holdings":                     {"보유 종목", "내 주식", "잔고"},
	"index_detail":                 {"지수 상세", "지수 정보"},
	"initialize_paper_trading":     {"모의투자 시작", "모의투자 초기화"},
	"investor_rankings":            {"투자자별 순위", "외국인 순매수 상위", "기관 순매수"},
	"investor_trading_rankings":    {"투자자별 순매수 순위", "외국인 순매도 상위"},
	"lending_expected":             {"주식 대여 예상 수익", "주식 빌려주기"},
	"lending_top_revenue":          {"주식 대여 순위", "대여 수익 순위"},
	"list_completed_paper_orders":  {"모의투자 체결 내역", "모의투자 주문 내역"},
	"list_pending_paper_orders":    {"모의투자 미체결"},
	"market_anomalies":             {"이상 급등", "지수 이상 움직임", "특이 동향"},
	"market_calendar":              {"휴장일", "장 운영 시간", "영업일"},
	"market_events":                {"경제 일정", "실적 발표 일정", "증시 캘린더"},
	"market_halt":                  {"서킷브레이커", "사이드카", "거래 중단"},
	"market_indicator_candles":     {"시장 지표 차트", "코스피 차트", "지수 차트"},
	"market_indicator_prices":      {"시장 지표", "국채 금리", "코스피 지수"},
	"market_indices":               {"주요 지수", "시장 지수", "해외 지수"},
	"market_investor_trading":      {"투자자별 매매 동향", "시장 수급"},
	"market_issues":                {"시장 이슈", "이슈 순위"},
	"market_key_events":            {"주요 일정", "경제 지표"},
	"market_news":                  {"시장 뉴스", "증시 뉴스"},
	"market_news_briefing":         {"시장 브리핑", "시황"},
	"market_option_hours":          {"옵션 거래 시간", "옵션 장 운영 시간"},
	"market_rankings":              {"시장 순위", "거래량 순위", "급등주", "등락률 순위"},
	"market_screener":              {"종목 골라보기", "조건 검색", "스크리너"},
	"market_stocks":                {"전체 종목", "상장 종목 목록", "종목 목록"},
	"market_trading_hours":         {"장 운영 시간", "거래 시간", "개장 시간"},
	"modify_conditional_order":     {"조건주문 수정", "조건주문 정정"},
	"modify_order":                 {"주문 정정", "주문 수정"},
	"news_briefing":                {"뉴스 브리핑", "뉴스 요약"},
	"notification_settings":        {"알림 설정"},
	"notification_status":          {"안 읽은 알림", "알림함"},
	"openapi_ip_list":              {"허용 IP", "IP 목록"},
	"openapi_ip_replace_current":   {"허용 IP 변경", "IP 교체"},
	"order":                        {"주문 상세", "주문 조회"},
	"order_funding":                {"증거금 부족", "주문 가능 여부", "필요 입금액"},
	"orderbook":                    {"호가", "호가창"},
	"orders":                       {"주문 목록", "주문 내역"},
	"pending_orders":               {"미체결 주문", "대기 중인 주문"},
	"place_conditional_order":      {"조건주문 등록", "조건 주문하기", "예약 매수"},
	"place_order":                  {"주문하기", "매수 주문", "매도 주문"},
	"place_paper_order":            {"모의투자 주문", "모의 매수"},
	"portfolio_briefing":           {"포트폴리오 브리핑", "보유 종목 브리핑"},
	"portfolio_folders":            {"보유 종목 폴더", "내 폴더"},
	"portfolio_performance":        {"자산 추이", "수익률 그래프"},
	"portfolio_snapshot":           {"특정일 자산", "날짜별 보유 종목"},
	"portfolio_snapshots":          {"일별 자산", "과거 자산"},
	"positions":                    {"보유 종목", "평가 손익", "수익률"},
	"price_alert_add":              {"목표가 알림 추가", "가격 알림 등록"},
	"price_alert_remove":           {"목표가 알림 삭제", "가격 알림 해제"},
	"price_alerts":                 {"목표가 알림", "가격 알림"},
	"price_limits":                 {"상한가", "상하한가", "가격 제한폭"},
	"prices":                       {"현재가", "여러 종목 현재가", "시세"},
	"prime_status":                 {"토스 프라임", "프라임 구독"},
	"profit_daily":                 {"일별 수익", "일별 실현 손익"},
	"profit_overview":              {"실현 손익", "누적 수익"},
	"profit_period":                {"기간별 수익", "기간별 실현 손익"},
	"quote":                        {"현재가", "주가 조회", "시세 조회"},
	"quote_chart":                  {"분봉 차트", "차트"},
	"quote_charts":                 {"여러 종목 차트", "미니 차트"},
	"quote_crypto":                 {"비트코인 시세", "코인 가격", "가상화폐"},
	"quote_filings":                {"공시", "종목 공시", "전자공시"},
	"quote_news":                   {"종목 뉴스", "뉴스"},
	"quote_option_chain":           {"옵션 체인", "옵션 행사가"},
	"quote_option_expiries":        {"옵션 만기일"},
	"quote_reasoning":              {"오른 이유", "왜 올랐어", "등락 이유"},
	"quote_reasons":                {"등락 이유", "오른 이유"},
	"quote_signals":                {"종목 신호", "호재"},
	"quote_target_price":           {"목표가", "목표 주가", "증권사 의견"},
	"screener_filter_ranges":       {"스크리너 필터", "조건검색 필터"},
	"screener_presets":             {"조건 검색 목록", "스크리너 조건"},
	"search_stocks":                {"종목 검색", "종목 찾기", "종목 코드"},
	"sector_catalog":               {"업종 목록", "업종 분류"},
	"sector_constituents":          {"업종 종목", "업종 구성 종목"},
	"sector_detail":                {"업종 상세"},
	"sector_etfs":                  {"업종 ETF", "섹터 ETF"},
	"sector_profile":               {"업종 정보", "업종 수익률"},
	"sector_rankings":              {"업종 순위", "섹터 순위"},
	"sectors":                      {"업종 등락률", "업종 현황"},
	"securities_transfer_accounts": {"주식 옮기기", "주식 이체", "타사 대체"},
	"sellable_quantity":            {"매도 가능 수량", "팔 수 있는 수량"},
	"stock_ranking":                {"인기 종목", "실시간 순위", "조회수 순위"},
	"stock_supply":                 {"종목 수급", "공매도", "신용 잔고", "프로그램 매매"},
	"stocks":                       {"종목 정보", "종목 기본 정보"},
	"tax_overseas":                 {"양도소득세", "해외주식 세금"},
	"strategies":                   {"전략 목록", "자동 주문 전략"},
	"strategy":                     {"전략 상세", "전략 규칙"},
	"delete_strategy":              {"전략 삭제", "자동 주문 전략 삭제"},
	"strategy_runs":                {"전략 실행 이력", "전략 실행 기록"},
	"tax_ria":                      {"양도세 절세", "절세 계좌"},
	"theme_rankings":               {"테마 순위", "인기 테마"},
	"trades":                       {"체결가", "실시간 체결"},
	"trading_flows":                {"종목 수급", "외국인 순매수"},
	"trading_settings":             {"거래 설정", "간편 주문"},
	"transaction_ledger":           {"거래 내역", "입출금 내역"},
	"transactions":                 {"거래 내역", "입출금 내역", "매매 내역"},
	"transactions_overview":        {"거래 내역 요약"},
	"warnings":                     {"투자 유의", "투자 경고", "거래 정지"},
	"watchlist":                    {"관심 종목", "관심종목 목록"},
	"watchlist_group_create":       {"관심종목 폴더 만들기", "관심 그룹 추가"},
	"watchlist_group_delete":       {"관심종목 폴더 삭제"},
	"watchlist_group_rename":       {"관심종목 폴더 이름 변경"},
	"watchlist_groups":             {"관심종목 폴더", "관심 그룹"},
	"watchlist_item_add":           {"관심종목 추가", "관심종목 등록"},
	"watchlist_item_remove":        {"관심종목 삭제", "관심종목 해제"},
	"watchlist_news":               {"관심종목 뉴스"},
}

// Each name must find its operation near the top: an agent reads the first few
// results, and one that finds nothing concludes the feature does not exist.
func TestEveryOperationIsFoundByItsKoreanNames(t *testing.T) {
	t.Parallel()
	const near = 8
	catalog := NewCatalog(featuregate.PaperTrading)
	for _, op := range catalog.List("", 0) {
		if len(koreanNames[op.ID]) == 0 {
			t.Errorf("%s: add the names Korean users call it to koreanNames", op.ID)
		}
	}
	for id, names := range koreanNames {
		if _, ok := catalog.Get(id); !ok {
			t.Errorf("koreanNames has unknown operation %q", id)
		}
		for _, name := range names {
			found := catalog.List(name, 0)
			at := slices.IndexFunc(found, func(o Operation) bool { return o.ID == id })
			if at < 0 || at >= near {
				t.Errorf("%q does not find %s near the top (position %d of %d)", name, id, at, len(found))
			}
		}
	}
}

// 조회, 확인 and the like only widen a query that would come back empty.
func TestFillerWordsDoNotEmptyOrWidenAQuery(t *testing.T) {
	t.Parallel()
	catalog := NewCatalog()
	ids := func(query string) (out []string) {
		for _, op := range catalog.List(query, 0) {
			out = append(out, op.ID)
		}
		return out
	}
	if got := ids("환율 확인"); !slices.Equal(got, ids("환율")) || len(got) == 0 {
		t.Errorf("환율 확인 = %v", got)
	}
	if got := ids("주문 조회"); !slices.Contains(got, "order") || len(got) >= len(ids("주문")) {
		t.Errorf("주문 조회 must keep its own matches: %v", got)
	}
	if got := ids("없는기능 조회"); len(got) != 0 {
		t.Errorf("없는기능 조회 = %v", got)
	}
}
