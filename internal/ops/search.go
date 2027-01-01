package ops

import (
	"strings"
	"unicode"
)

// searchKeywords holds the everyday words, mostly Korean, that people use for an
// operation but its id, path, and English summary lack. They only widen search;
// no output shows them. Keep them here rather than in Summary, which every
// list_operations call pays for.
var searchKeywords = map[string]string{
	"auth_status":  "로그인 상태 인증 세션 만료 연결",
	"accounts":     "내 계좌 계좌 목록 계좌번호",
	"buying_power": "매수 가능 금액 주문 가능 예수금 현금",
	"holdings":     "보유종목 잔고 보유 주식 내 주식 portfolio positions",
	"positions":    "보유종목 잔고 보유 주식 내 주식 평가손익 수익률 portfolio holdings",

	"transaction_ledger":    "거래내역 입출금 정산 원장 transaction history",
	"transactions":          "거래내역 입출금 매매내역 transaction history",
	"transactions_overview": "거래내역 요약 입출금 transaction history",

	"orders":                   "주문 내역 목록 조회 order history",
	"order":                    "주문 조회 단건 상세",
	"completed_orders":         "완료된 주문 지난 주문 주문 내역 체결 내역 완료 취소 order history filled trade history",
	"pending_orders":           "대기 중인 주문 미체결 주문 대기 주문 open orders",
	"conditional_orders":       "조회 조건주문 예약주문 목록 스탑로스 stop loss",
	"conditional_order":        "조건주문 상세 조건주문 예약주문 조회 단건 stop loss",
	"strategies":               "자동 주문 전략 목록 전략 목록 매매 전략 strategy list",
	"strategy":                 "전략 상세 전략 규칙 자동 주문 전략 상세 조회 단건 trading rules",
	"delete_strategy":          "전략 삭제 자동 주문 전략 삭제 전략 중지 멈추기 strategy delete stop",
	"strategy_runs":            "전략 실행 이력 전략 실행 기록 자동 주문 전략 실행 결과 runs history",
	"sellable_quantity":        "팔 수 있는 수량 매도 가능 수량",
	"order_funding":            "주문 가능 여부 필요 입금액 주문 가능 증거금 부족 금액 입금 환전 필요",
	"auto_trades":              "자동주문 자동매매 감시주문 스탑로스 익절 손절 stop loss take profit",
	"place_order":              "주문하기 매수 매도 구매 판매 buy sell",
	"cancel_order":             "주문 취소",
	"modify_order":             "주문 정정 수정 amend",
	"place_conditional_order":  "조건 주문하기 예약 매수 예약 매도 조건주문 예약주문 등록 스탑로스 익절 손절 stop loss take profit",
	"cancel_conditional_order": "조건주문 예약주문 취소",
	"modify_conditional_order": "조건주문 예약주문 정정 수정 amend",

	"quote":         "현재가 시세 주가 가격 종목 시가총액 52주 stock price",
	"quote_chart":   "차트 캔들 봉 분봉 chart price history",
	"prices":        "여러 종목 현재가 시세 주가 가격 stock price quote",
	"stocks":        "종목 정보 기본정보 stock info",
	"orderbook":     "호가 호가창 매수호가 매도호가",
	"trades":        "실시간 체결 체결 체결가 틱 ticks",
	"candles":       "과거 주가 차트 캔들 봉 일봉 분봉 chart price history",
	"price_limits":  "상하한가 가격 제한폭 상한가 하한가 가격제한",
	"warnings":      "투자경고 투자주의 유의종목 거래정지",
	"exchange_rate": "환율 환전 달러 원달러 currency fx",
	"commissions":   "종목별 수수료 수수료 거래세",
	"market_stocks": "전체 종목 전종목 종목 목록 상장 종목 코스피 코스닥 all stocks",
	"search_stocks": "종목 검색 종목코드 찾기 symbol ticker find",

	"sector_catalog":            "업종 섹터 분류 목록",
	"sector_rankings":           "업종 섹터 순위 등락률",
	"sector_profile":            "업종 섹터 정보 수익률",
	"sector_constituents":       "업종 섹터 구성종목 편입 종목",
	"sector_etfs":               "업종 섹터 관련 etf",
	"sectors":                   "업종 현황 업종 섹터 등락률",
	"sector_detail":             "업종 섹터 상세 구성종목 뉴스",
	"theme_rankings":            "인기 테마 테마 순위 테마주",
	"stock_ranking":             "인기 종목 순위 실시간 조회수 popular",
	"investor_rankings":         "외국인 순매수 상위 투자자별 순매수 순위 외국인 기관 개인",
	"investor_trading_rankings": "순매도 상위 투자자별 순매수 순매도 순위 외국인 기관 개인",
	"market_investor_trading":   "투자자별 매매동향 시장 수급 외국인 기관 개인",
	"stock_supply":              "신용 잔고 종목 수급 투자자별 외국인 기관 공매도 신용 대차 프로그램 매매",
	"trading_flows":             "종목 수급 투자자별 순매수 외국인 기관 개인",
	"market_calendar":           "장 운영 시간 휴장일 개장일 장 시간 거래시간 영업일 market hours trading hours open close",
	"market_trading_hours":      "장 운영 시간 장 시간 거래시간 개장 마감 정규장 프리마켓 애프터마켓 market hours open close",
	"market_rankings":           "시장 순위 등락률 순위 급등 급락 거래대금 거래량 순위 급등주 급락주 상승률 하락률 top gainers losers",
	"market_indicator_prices":   "시장 지표 코스피 코스닥 지수 국채 금리 bond yield",
	"market_indicator_candles":  "시장 지표 차트 코스피 코스닥 지수 국채 금리 차트 일봉 bond yield chart",
	"market_option_hours":       "옵션 장 운영 시간 옵션 거래시간 장 시간 market hours trading hours",
	"market_indices":            "시장 지수 해외 지수 미국 지수 지수 코스피 코스닥 나스닥 다우 주요 지수",
	"index_detail":              "지수 상세 코스피 코스닥 나스닥",
	"market_halt":               "서킷브레이커 사이드카 거래중단",
	"market_anomalies":          "특이 동향 지수 이상 급등 급락 특이 움직임",
	"market_news":               "증시 뉴스 뉴스 시장 뉴스 기사",
	"market_issues":             "시장 이슈 순위 이슈 화제 주제 뉴스",
	"market_events":             "증시 캘린더 경제 일정 캘린더 실적 발표 휴장 economic calendar",
	"market_key_events":         "주요 일정 경제 지표 실적 발표 economic calendar",

	"ai_signals":           "ai 시그널 신호",
	"ai_signal_detail":     "ai 시그널 신호 근거 상세",
	"news_briefing":        "뉴스 브리핑 맞춤 ai 요약",
	"market_news_briefing": "시장 뉴스 브리핑 시황 ai 요약",
	"quote_reasoning":      "왜 올랐어 왜 내렸어 등락 이유 주가 상승 하락 이유 오른 이유 내린 이유",
	"quote_reasons":        "등락 이유 오른 이유 내린 이유 주가 상승 하락 이유 여러 종목",
	"quote_signals":        "종목 신호 호재 악재",
	"quote_news":           "종목 뉴스 종목별 뉴스 기사 stock news",
	"quote_filings":        "종목 공시 전자공시 다트 사업보고서 disclosure filings",
	"quote_target_price":   "목표가 목표주가 애널리스트 증권사 의견 컨센서스 analyst consensus",
	"quote_charts":         "차트 미니차트 여러 종목 분봉",
	"quote_crypto":         "가상화폐 코인 가격 코인 암호화폐 비트코인 김치프리미엄 시세 bitcoin price",

	"quote_option_expiries": "옵션 만기일",
	"quote_option_chain":    "옵션 체인 행사가 콜 풋",

	"market_screener":        "종목 골라보기 스크리너 조건검색 실행 결과 screen stocks",
	"screener_presets":       "조건 검색 목록 종목 골라보기 스크리너 조건검색 조건식",
	"screener_filter_ranges": "종목 골라보기 스크리너 조건검색 필터 범위",
	"community_rankings":     "커뮤니티 순위 인플루언서 수익률 팔로워",
	"community_boards":       "종목 토론방 커뮤니티 라운지 게시판",

	"earning_calls":           "어닝콜 실적 발표 일정 earnings",
	"earnings_major":          "어닝콜 실적 발표 주요 기업 earnings",
	"earning_call_detail":     "어닝콜 실적 발표 상세 음성 자료 earnings",
	"earning_call_transcript": "어닝콜 녹취록 스크립트 번역 요약 earnings",
	"earning_call_report":     "어닝콜 실적 분석 리포트 earnings",

	"lending_expected":    "주식 빌려주기 주식 대여 예상 수익 securities lending",
	"lending_top_revenue": "주식 대여 대주 수익 순위 securities lending",

	"accumulation_plans":          "주식 모으기 적립식 투자 적립식 자동매수 정기매수 목록 dca",
	"accumulation_status":         "주식 모으기 상태 적립식 자동매수 정기매수 종목별 dca",
	"accumulation_funding_status": "주식모으기 출금계좌 오픈뱅킹 자동충전",

	"profit_overview":       "실현손익 누적 수익 판매수익",
	"profit_period":         "실현손익 기간별 수익 판매수익",
	"profit_daily":          "실현손익 일별 종목별 수익 판매수익",
	"dividends":             "배당 배당금 배당 내역 분배금 dividend income",
	"tax_overseas":          "해외주식 양도소득세 양도세 세금 capital gains",
	"tax_ria":               "해외주식 양도세 절세 세금 국내시장 복귀 계좌",
	"portfolio_performance": "자산 추이 수익률 평가금액 그래프",
	"portfolio_snapshots":   "일별 자산 평가 내역 과거 잔고",
	"portfolio_snapshot":    "특정일 날짜별 특정 날짜 자산 평가 과거 잔고 보유종목",
	"portfolio_folders":     "내 폴더 보유종목 폴더 그룹 수수료 후 수익",
	"portfolio_briefing":    "포트폴리오 브리핑 보유종목 브리핑 어닝콜 뉴스 미체결",
	"hidden_holdings":       "숨김 종목 숨긴 보유종목",
	"hidden_holding_hide":   "보유종목 숨기기 숨김",
	"hidden_holding_show":   "숨긴 종목 다시 보기 숨김 해제 보유종목 다시 보기",

	"account_detail":               "계좌 상세 출금 가능 금액 미수거래 계좌관리",
	"account_summary":              "계좌 요약 총자산 예수금 평가손익 balance",
	"account_overview":             "전체 계좌 총자산 자녀 계좌",
	"account_receivable":           "미수금 반대매매 납부",
	"account_interest":             "이자 예탁금이용료",
	"account_access_status":        "최근 로그인 기록 계좌 동결 사고 계좌",
	"account_commission":           "내 계좌 수수료 fee",
	"prime_status":                 "토스프라임 구독 혜택",
	"securities_transfer_accounts": "타사 대체 주식 옮기기 이체 대체출고 계좌",
	"trading_settings":             "거래 설정 간편주문 거래소 선택 nxt",
	"notification_settings":        "알림 설정",
	"notification_status":          "알림함 안 읽은 알림 상태",
	"price_alerts":                 "목표가 알림 가격 알림 목록",
	"price_alert_add":              "목표가 알림 가격 알림 추가 등록",
	"price_alert_remove":           "목표가 알림 가격 알림 삭제 해제",
	"openapi_ip_list":              "허용 ip 목록 공인 아이피",
	"openapi_ip_replace_current":   "허용 ip 교체 변경 공인 아이피",

	"watchlist":              "관심종목 목록 관심종목 관심 주식 찜 favorites",
	"watchlist_groups":       "관심종목 폴더 그룹 목록",
	"watchlist_news":         "관심종목 뉴스",
	"watchlist_group_create": "관심종목 폴더 그룹 만들기 추가",
	"watchlist_group_rename": "관심종목 폴더 그룹 이름 변경",
	"watchlist_group_delete": "관심종목 폴더 그룹 삭제",
	"watchlist_item_add":     "관심종목 추가 등록",
	"watchlist_item_remove":  "관심종목 해제 관심종목 삭제 제거",

	"history_list":         "저장된 기록 로컬 저장 기록 목록",
	"history_positions":    "저장된 보유 종목 로컬 저장 과거 보유종목",
	"history_transactions": "저장된 거래 내역 로컬 저장 과거 거래내역 검색",
	"history_compare":      "로컬 저장 보유종목 비교 변화",
	"history_sync":         "로컬 저장 동기화 기록",

	"get_paper_trading_status":    "모의투자 상태 잔고",
	"list_pending_paper_orders":   "모의투자 미체결 주문",
	"list_completed_paper_orders": "모의투자 체결 주문 내역",
	"initialize_paper_trading":    "모의투자 시작 초기화",
	"deposit_paper_cash":          "모의투자 입금 충전",
	"place_paper_order":           "모의투자 주문 매수 매도",
	"cancel_paper_order":          "모의투자 주문 취소",
	"cancel_all_paper_orders":     "모두 취소 모의투자 주문 전체 취소",
}

// fillerWords say what to do with a thing rather than which thing, so a query
// must not come back empty because an operation does not mention them.
var fillerWords = []string{"조회", "확인", "보기", "정보"}

// searchText is what a query is matched against, lower-cased.
func (o Operation) searchText() string {
	return strings.ToLower(strings.Join([]string{
		o.ID, strings.Join(o.Aliases, " "), o.Path, o.Domain, o.Environment, o.Experimental,
		o.Category, o.Summary, o.Notes, searchKeywords[o.ID],
	}, " "))
}

// matchesWord reports whether text contains word. Korean compounds are written
// with or without a space (체결 내역, 체결내역), so spaces do not count there.
func matchesWord(text, word string) bool {
	if strings.Contains(text, word) {
		return true
	}
	hangul := strings.ContainsFunc(word, func(r rune) bool { return unicode.Is(unicode.Hangul, r) })
	return hangul && strings.Contains(strings.ReplaceAll(text, " ", ""), word)
}
