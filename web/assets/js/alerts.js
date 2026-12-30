// Alerts 화면. 조건과 열어 둔 Alert(id)는 주소에 둔다. 목록은 조건이 바뀌거나 조회를 누를 때만 읽는다.
(function () {
	const { api, format } = MiniSIEM;

	const DAY = 24 * 3600 * 1000;
	const RANGES = { "1h": DAY / 24, "24h": DAY, "7d": 7 * DAY, "30d": 30 * DAY };
	const PAGE_SIZE = 50;
	const MAX_SEARCH = 30 * DAY; // 검색 한 번의 최대 기간
	const EVIDENCE_SPAN = DAY; // 근거는 모두 last_seen 전의 평가 구간 하나에 있고, 그 구간은 하루를 넘지 않는다.
	const EVIDENCE_SHOWN = 5; // 근거는 100건까지 온다. 앞의 것만 바로 보여 그 아래의 담당자와 메모가 멀어지지 않게 한다.
	const EVIDENCE_FIELDS = ["src_ip", "username", "host", "dst_ip", "action", "category", "process_name", "event_code", "source_type"];
	const AROUND = 5 * 60 * 1000, NEARBY = 30 * 60 * 1000; // 펼친 근거의 "앞뒤 5분"과 "이 값만 · 앞뒤 30분"
	const NEXT = { open: ["investigating", "closed"], investigating: ["closed"], closed: ["investigating"] };
	const GROUPS_SHOWN = 10, ADDED_SHOWN = 5; // 그룹 목록에 바로 보이는 수, 닫지 못했을 때 상자에 보이는 더해진 그룹의 수

	// 담당자와 메모는 저장하는 순서가 같고 요청과 글만 다르다. 입력란의 id는 alert-이름이다.
	const WORK = {
		assignee: { method: "PATCH", path: "/assignee", field: "assignee", saving: "담당자를 저장하는 중…", saved: "담당자를 저장했습니다.",
			unsure: "담당자가 저장됐는지 알 수 없음: ", failed: "담당자를 저장하지 못함: ", check: "Alert를 다시 읽으면 지금 담당자가 보입니다." },
		note: { method: "POST", path: "/notes", field: "body", saving: "메모를 저장하는 중…", saved: "메모를 저장했습니다.",
			unsure: "메모가 저장됐는지 알 수 없음: ", failed: "메모를 저장하지 못함: ",
			check: "바로 다시 저장하면 같은 메모가 두 번 남을 수 있습니다. Alert를 다시 읽어 메모가 있는지 먼저 확인하세요." },
	};

	// 고정된 틀이다. 값은 넣지 않고, 아래에서 모두 텍스트로 채운다.
	const TEMPLATE = `
		<form id="alerts-form" class="filters" novalidate>
			<label>상태
				<select id="alerts-status-filter">
					<option value="">전체</option>
					<option value="open">열림</option>
					<option value="investigating">조사 중</option>
					<option value="closed">닫힘</option>
				</select>
			</label>
			<label>심각도
				<select id="alerts-severity">
					<option value="">전체</option>
					<option value="5">5 치명</option>
					<option value="4">4 높음</option>
					<option value="3">3 보통</option>
					<option value="2">2 낮음</option>
					<option value="1">1 정보</option>
				</select>
			</label>
			<label class="filter-rule">규칙 <select id="alerts-rule"><option value="">전체</option></select></label>
			<label class="filter-group">그룹 <input id="alerts-group" type="text" class="mono" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="src_ip=203.0.113.5" title="필드=값으로 적습니다. 예: src_ip=203.0.113.5, username=alice" aria-describedby="alerts-group-hint"></label>
			<label>만든 시각
				<select id="alerts-range">
					<option value="">전체</option>
					<option value="1h">최근 1시간</option>
					<option value="24h">최근 24시간</option>
					<option value="7d">최근 7일</option>
					<option value="30d">최근 30일</option>
					<option value="custom">직접 지정</option>
				</select>
			</label>
			<label class="alerts-custom">시작 <input id="alerts-from" type="datetime-local" step="1"></label>
			<label class="alerts-custom">끝 <input id="alerts-to" type="datetime-local" step="1"></label>
			<button type="submit" class="primary">조회</button>
		</form>
		<!-- 줄을 차지하지 않는다. 조건 아래가 한 줄 늘면 옆 상세가 그만큼 내려가 낮은 창(1280×600)에서 메모 입력란이 화면 밖으로 나간다.
		     열릴 때만 접으면 누른 줄이 움직인다. 보기 글이 모양을 보이고, 이 글은 낭독기와 입력란의 title에 둔다. -->
		<p id="alerts-group-hint" class="visually-hidden">그룹은 필드=값으로 적습니다. 예: src_ip=203.0.113.5, username=alice</p>
		<div id="alerts-group-error" role="alert"></div>
		<p id="alerts-rule-note" class="note" hidden>규칙 목록을 읽지 못했습니다. 조회를 누르면 다시 읽습니다.</p>
		<div id="alerts-error" role="alert"></div>
		<div class="search-bar"><p id="alerts-status" class="list-status" role="status" tabindex="-1"></p></div>
		<div id="alerts-results">
			<div class="alerts-head" aria-hidden="true"><span>만든 시각 ↓</span><span>심각도</span><span>제목</span><span class="alert-owner">담당자</span><span>상태</span><span class="number">이벤트 수</span></div>
			<ul id="alerts-list" class="recent-alerts plain-list" aria-label="Alert, 만든 시각의 최신순"></ul>
			<div id="alerts-more"></div>
		</div>
		<dialog id="alert-drawer" class="side" aria-labelledby="alert-title">
			<div class="drawer">
				<header><h2 id="alert-title"></h2><span id="alert-position" role="status"></span><button type="button" id="alert-prev" aria-label="앞 Alert"></button><button type="button" id="alert-next" aria-label="다음 Alert"></button><button type="button" id="alert-close">상세 닫기</button></header>
				<div id="alert-state"></div>
				<div id="alert-body"></div>
				<form id="alert-assignee-form" class="alert-work" novalidate>
					<label for="alert-assignee" id="alert-assignee-title" tabindex="-1">담당자</label> <b id="alert-assigned"></b>
					<div class="actions"><input id="alert-assignee" type="text" autocomplete="off" aria-describedby="alert-assignee-hint"><button type="submit">담당자 저장</button></div>
					<small id="alert-assignee-hint">200바이트까지. 비우고 저장하면 담당자가 없어집니다. 누구나 적을 수 있고 로그인한 사람과 같은지 확인하지 않습니다.</small>
				</form>
				<p id="alert-assignee-status" class="notice" role="status" tabindex="-1"></p>
				<div id="alert-assignee-error" role="alert"></div>
				<h3 class="alert-work" id="alert-notes-title" tabindex="-1">메모</h3>
				<ul id="alert-notes" class="alert-work plain-list" tabindex="0" aria-label="메모, 오래된 순"></ul>
				<form id="alert-note-form" class="alert-work" novalidate>
					<textarea id="alert-note" rows="3" aria-label="새 메모" aria-describedby="alert-note-hint"></textarea>
					<small id="alert-note-hint">4,096바이트까지. 저장한 메모는 고치거나 지울 수 없습니다.</small>
					<div class="actions"><button type="submit">메모 저장</button></div>
				</form>
				<p id="alert-note-status" class="notice" role="status" tabindex="-1"></p>
				<div id="alert-note-error" role="alert"></div>
			</div>
		</dialog>`;

	let $status, $error, $results, $list, $more, $drawer, $state, $body;
	let filter;    // 지금 목록의 조건. { key, query, from, to }. key는 주소에서 id를 뺀 것이다.
	let shown;     // 날짜 입력에 넣은 값. 사용자가 고쳤는지 비교한다.
	let count;     // 목록에 있는 Alert의 수
	let detailId;  // 열어 둔 Alert. 없으면 null이다.
	let rulesRead; // 규칙 목록을 읽었거나 읽는 중이다.
	let current;   // 상세에 보이는 Alert. 읽는 중이거나 읽지 못했으면 null이다.
	let behind;    // 저장한 것이 화면의 담당자와 메모에 아직 없을 수 있다.
	let stored;    // 상세에 보이는 저장된 담당자. 아직 읽지 않았으면 undefined다.
	let restored;  // 이 Alert를 열면서 고치던 담당자를 되살렸다. 처음 그릴 때 알린다.
	let side;      // 목록 옆에 두는 상세(format.side)
	let head;      // 상세 머리의 높이를 재는 ResizeObserver. 제목의 줄 수에 따라 달라지고, 안내가 그 아래에 붙는다.
	let asked;     // 조회를 눌렀다. 조건이 같아도 목록을 다시 읽는다.
	let base;      // 화면에 있는 목록을 만든 조건. 그때 폼에 있던 값이다. 목록이 없으면 null이다.
	let unapplied; // 폼이 base와 다르면 알리는 표시(format.unapplied)
	let from;      // 마우스로 누른 줄의 링크이거나 ∧∨. { el, id }. 상세를 연 뒤 focus를 거기에 둔다.
	// 닫기를 보냈는데 닫히지 않았다(그사이 그룹이 늘어 거절됐거나 답을 잃었다). { id, from: 그 요청이 보낸 수 }. 이어서 또 닫지 못해도 처음의 from을 둔다.
	// 더해진 그룹은 저장하지 않는다. 낡는다. 상자와 "새로"는 늘 지금 목록의 앞 (group_count - from)개다(grownCount).
	// 서버는 그룹을 최근에 더해진 순으로 모두 주고, 뒤에 더해진 것의 시각은 반드시 앞의 것보다 뒤다.
	// 상태를 바꾸는 데 성공했거나, 다른 Alert를 열었거나, 다시 읽은 상태가 닫힘이면 비운다. 상세를 닫으면 다음에 열 때 비운다.
	let refused;
	let grouping;  // 지금 기다리는 그룹 읽기(readGroups). 상태를 바꾸기 시작하면 버린다.
	let found;     // 지금 목록을 그룹으로 찾았으면 서버가 저장된 모양으로 돌려준 그 값. 아니면 ""다.
	let rolled;    // 상세에 보이는 묶음 Alert(group_count가 1 이상). { alert, groups, rule, unread: 그룹을 읽지 못한 횟수 }. 보통 Alert면 null이다.
	let view;      // 그룹 목록을 보는 방법. { all: 모두 보기, find: 찾는 값, order: "added" | "events" }. 다른 Alert로 가면 처음으로 돌아간다.
	let stay;      // 다시 읽기가 실패하기 전에 담당자와 메모를 보고 있었다. 다시 시도해 본문이 돌아올 때 그 자리를 지킨다.
	const drafts = new Map(); // Alert마다 저장하지 않은 메모. 상세를 닫거나 화면을 옮겨도 남고, 새로고침하면 사라진다.
	// Alert마다 고치던 담당자. { value: 입력란의 값, saved: 그때 저장돼 있던 담당자 }. 일부러 비운 것도 고친 것이다.
	// 담당자 저장에는 409가 없어 나중 것이 남는다. 그사이 저장된 값이 바뀌었으면 알리기만 한다.
	// 저장된 값을 모르는 동안(저장하는 중이거나 저장의 결과를 모를 때)에는 입력란이 앞의 값과 같아도 지우지 않는다.
	// 지우는 것은 저장된 값을 알았을 때뿐이다: 저장 성공, 확실한 거부, 다시 읽음.
	const edits = new Map();
	const unsure = new Map(); // 결과를 모르는 담당자 저장이 보낸 값. 다시 읽을 때까지 둔다.
	const RESTORED = "저장하지 않은 담당자 입력을 되살렸습니다.";
	const UNSAVED = { note: "저장하지 않은 메모 있음", assignee: "저장하지 않은 담당자 입력 있음" };
	const KEPT = { note: drafts, assignee: edits };
	const sending = new Set(); // 저장하는 중인 것. 닫았다 다시 열어도 같은 것을 두 번 보내지 않게 한다.
	let leaving, listing, reading; // 화면, 목록, 상세의 AbortController
	let glance = {};            // 상세 맨 위의 한 줄에 적는, 마지막으로 안 값. { status, assignee, ids, events, notes }
	const opened = new Set();   // 펼쳐 둔 근거의 id. 같은 Alert를 다시 읽어도 남고 다른 Alert로 가면 잊는다.
	const raws = new Map();     // 근거의 원본. id → { loading } | { text } | { error }. opened와 같이 잊는다.
	let rawing;                 // 원본을 읽는 요청의 AbortController. 상세를 다시 읽어도(reading) 취소하지 않는다.

	// 저장하지 않은 글은 새로고침하거나 창을 닫으면 사라진다. 그 전에 브라우저가 묻게 한다.
	// 사용자가 바뀌어 페이지를 새로 읽을 때는 login.js가 이 이름으로 푼다.
	$(window).on("beforeunload.drafts", function (event) {
		if (!drafts.size && !edits.size) return;
		event.preventDefault();
		if (event.originalEvent) event.originalEvent.returnValue = true; // preventDefault만으로는 묻지 않는 브라우저가 있다.
	});

	function button(text) { return $("<button>").attr("type", "button").text(text); }

	function open($root) {
		$root.html(TEMPLATE);
		$status = $("#alerts-status");
		$error = $("#alerts-error");
		$results = $("#alerts-results");
		$list = $("#alerts-list");
		$more = $("#alerts-more");
		$drawer = $("#alert-drawer");
		$state = $("#alert-state");
		$body = $("#alert-body");
		filter = detailId = current = from = base = null;
		asked = false;
		unapplied = format.unapplied($("#alerts-form"), function () {
			if (!base) return null;
			const now = formValues();
			// 시작과 끝은 직접 지정일 때만 조건이다.
			return { ids: Object.keys(now).filter(function (id) { return now[id] !== base[id] && (now["alerts-range"] === "custom" || !/-(from|to)$/.test(id)); }),
				before: describe(base) };
		});
		$status.after(unapplied.$stale);
		side = format.side($drawer[0], { list: $list, near: "#alert-drawer, #alerts-list", close: dismiss, closer: $("#alert-close")[0], keep: keepRow,
			// 폭에 따라 본문의 줄 수가 달라져도 보고 있던 담당자와 메모가 제자리에 있다. 본문을 읽던 중이면 그대로 둔다.
			anchor: function () {
				const form = $("#alert-assignee-form:not([hidden])")[0];
				return form && form.getBoundingClientRect().top < $drawer[0].getBoundingClientRect().bottom ? form : null;
			} });
		rulesRead = false;
		leaving = new AbortController();

		$("#alerts-form").on("submit", function (event) { event.preventDefault(); submit(); });
		$("#alerts-range").on("change", showCustom);
		$(".alerts-custom input").on("input", clearInvalid);
		for (const kind of Object.keys(WORK)) $("#alert-" + kind + "-form").on("submit", function (event) { event.preventDefault(); save(kind); });
		$("#alert-note").on("input", function () {
			if (!detailId) return; // 글자를 조합하는 중에 닫혔다.
			if (this.value) drafts.set(detailId, this.value);
			else drafts.delete(detailId);
			mark(detailId);
		});
		$("#alert-assignee").on("input", function () {
			if (!detailId) return;
			if (same(this.value, stored) && !unknown(detailId)) edits.delete(detailId); // 되돌렸다.
			else edits.set(detailId, { value: this.value, saved: stored });
			mark(detailId);
		});
		// 주소를 바로 바꾸고 상세는 주소를 따라 닫는다. 늦게 오는 close 이벤트에서 바꾸면 그사이 누른 다른 링크를 되돌린다.
		const header = $drawer.find("header")[0];
		head = new ResizeObserver(function () { $drawer[0].style.setProperty("--alert-head", header.offsetHeight + "px"); });
		head.observe(header);
		$("#alert-close").on("click", leaveDetail);
		// 줄과 ∧∨는 주소를 바꾸고 상세는 주소를 따른다. 뒤로 가기가 앞에 보던 Alert로 돌아간다.
		$list.on("click", "a", function (event) { from = event.detail ? { el: this, id: this.closest("li").dataset.id } : null; }); // 키보드로 누르면 detail이 0이다.
		$("#alert-prev, #alert-next").on("click", function () {
			const $rows = $list.children(), to = $rows[$rows.index(rowOf(detailId)) + (this.id === "alert-prev" ? -1 : 1)];
			from = { el: this, id: to.dataset.id };
			location.hash = $(to).find("a").attr("href");
		});
		let pressed; // 누르기 시작한 곳. 안에서 글을 끌어 고르다 바깥에서 놓은 것은 바깥을 누른 것이 아니다.
		$drawer.on("mousedown", function (event) { pressed = event.target; })
			.on("click", function (event) { if (event.target === this && pressed === this && this.matches(":modal")) leaveDetail(); }) // 모달의 바깥을 누름
			.on("cancel", function (event) { event.preventDefault(); leaveDetail(); }) // Escape
			// 브라우저가 cancel을 막지 못하게 하고 닫은 경우다. 주소를 따라 닫았으면 detailId가 비어 있다.
			.on("close", function () { if (!this.open && detailId) leaveDetail(); });
	}

	function close() {
		side.stop();
		head.disconnect();
		leaving.abort();
		listing.abort();
		closeDetail();
	}

	function leaveDetail() { MiniSIEM.go("alerts", filter.key); }

	// 옆 상세의 Esc, 그리고 폭이 바뀌었는데 다른 모달(로그인)이 떠 있어 다시 열 수 없을 때.
	// 로그인을 받는 동안에는 주소를 바꿔도 화면이 따르지 않는다. 바로 닫고, 로그인한 뒤에 다시 열리지 않게 주소에서 id를 뺀다.
	function dismiss() {
		if (!document.querySelector("dialog:modal:not(#alert-drawer)")) return leaveDetail();
		// 그사이 뒤로 가기로 다른 주소에 가 있으면 그 주소는 건드리지 않는다.
		const params = new URLSearchParams(location.hash.startsWith("#/alerts?") ? location.hash.slice(9) : "");
		const here = (params.get("id") || "").toLowerCase() === detailId;
		params.delete("id"); // 조건은 지금 주소의 것을 둔다.
		closeDetail();
		if (here) history.replaceState(null, "", format.link("alerts", params));
	}

	const FILTERS = [["상태", "status-filter"], ["심각도", "severity"], ["규칙", "rule"], ["그룹", "group"], ["만든 시각", "range"], ["시작", "from"], ["끝", "to"]];

	// 폼에 있는 값. 입력란의 id가 키다.
	function formValues() {
		const values = Object.fromEntries(FILTERS.map(function ([, id]) { return ["alerts-" + id, $("#alerts-" + id).val()]; }));
		// 시작과 끝이 빈 직접 지정은 "전체"와 같은 조건이다.
		if (values["alerts-range"] === "custom" && !values["alerts-from"] && !values["alerts-to"]) values["alerts-range"] = "";
		return values;
	}

	// 폼에 있던 값을 읽을 수 있게 적는다. 규칙의 이름은 늦게 올 수 있어 보여 줄 때 찾는다.
	function describe(values) {
		const custom = values["alerts-range"] === "custom";
		return FILTERS.map(function ([name, id]) {
			const value = values["alerts-" + id];
			if (!value || (/^(from|to)$/.test(id) && !custom) || (id === "range" && custom)) return null;
			const $input = $("#alerts-" + id);
			return name + " " + ($input.is("select") ? $input.children().filter(function () { return this.value === value; }).text() : id === "group" ? value : value.replace("T", " "));
		}).filter(Boolean).join(", ") || "조건 없음";
	}

	function clearInvalid() {
		$(".alerts-custom input").removeAttr("aria-invalid aria-describedby");
		$("#alerts-group").removeAttr("aria-invalid").attr("aria-describedby", "alerts-group-hint");
		$("#alerts-group-error").empty();
	}

	function showCustom() { $(".alerts-custom").toggle($("#alerts-range").val() === "custom"); }

	function update(params) {
		const id = (params.get("id") || "").toLowerCase() || null; // 서버는 대문자도 받고 소문자로 응답한다.
		const rest = new URLSearchParams(params);
		rest.delete("id");
		const key = rest.toString();
		// 상세를 열고 닫을 때는 목록을 그대로 둔다. 같은 주소로 다시 왔으면 다시 읽는다.
		if (!filter || key !== filter.key || id === detailId || asked) {
			showFilter(params, key);
			asked = false;
			load();
		}
		if (id) openDetail(id);
		else closeDetail();
	}

	// ---- 조건 ----

	function showFilter(params, key) {
		// 모르는 이름과 값은 그대로 보내 서버가 거부하게 한다. 무시하면 전체 목록이 조건에 맞는 결과처럼 보인다.
		const query = new URLSearchParams(key);
		const range = query.get("range") || "";
		let from = query.get("from"), to = query.get("to");
		const custom = !range && (from || to);
		if (Object.hasOwn(RANGES, range) && !from && !to) {
			from = new Date(api.now() - RANGES[range]).toISOString();
			query.delete("range");
			query.set("from", from);
		}
		filter = { key: key, query: query, from: from, to: to };
		found = ""; // 앞 조건의 값으로 상세의 그룹을 좁히지 않는다. 목록이 오면 다시 안다.

		const rule = (query.get("rule_id") || "").toLowerCase();
		if (!ruleOption(rule).length) addRule(rule, "목록에 없는 규칙 " + rule.slice(0, 8));
		$("#alerts-status-filter").val(query.get("status") || "");
		$("#alerts-severity").val(query.get("severity") || "");
		$("#alerts-rule").val(rule);
		$("#alerts-group").val(query.get("group") || "");
		$("#alerts-range").val(custom ? "custom" : range);
		shown = {};
		for (const [name, value] of [["from", from], ["to", to]]) {
			// 날짜 입력은 형식을 바꿔 돌려주므로 돌려받은 값을 기억한다.
			shown[name] = $("#alerts-" + name).val(custom && value ? format.time(value).replace(" ", "T") : "").val();
		}
		showCustom();
		clearInvalid();
		filter.form = formValues();
		// 조회를 눌렀으면 목록이 올 때까지 표시를 그대로 둔다. 화면에 있는 것은 아직 앞의 목록이다.
		// 주소로 조건이 바뀐 것이면(뒤로 가기) 폼이 주소의 값이므로 지운다.
		if (!asked) base = null;
		unapplied.draw();
		const readable = [from, to].every(function (value) { return !value || !isNaN(new Date(value)); });
		if (from && readable) MiniSIEM.showRange(from, to || api.now());
		else $("#time-range").empty();
	}

	function submit() {
		clearInvalid();
		const params = {};
		// 그룹의 값은 고치지 않고 그대로 보낸다. 서버가 검색식의 조건 하나로 읽는다.
		for (const [name, id] of [["status", "status-filter"], ["severity", "severity"], ["rule_id", "rule"], ["group", "group"]]) {
			const value = $("#alerts-" + id).val();
			if (value) params[name] = value;
		}
		const range = $("#alerts-range").val();
		if (range === "custom") {
			for (const name of ["from", "to"]) {
				const input = $("#alerts-" + name)[0];
				if (input.validity.badInput || (input.value && isNaN(new Date(input.value)))) {
					$error.empty().append(format.errorBox({ title: "기간을 읽을 수 없음", message: "날짜와 시각을 모두 입력하거나 모두 비우세요. 연도는 네 자리입니다." }));
					$(input).attr({ "aria-invalid": "true", "aria-describedby": "alerts-error" }).trigger("focus");
					return;
				}
				if (input.value) params[name] = input.value === shown[name] ? filter[name] : new Date(input.value).toISOString();
			}
		} else if (range) {
			params.range = range;
		}
		// 그룹 조건은 서버가 읽는다. "필드=값" 하나의 꼴이 아닌 것(= 이 없음, = 앞이 받는 필드 이름이 아님, 빈 값)만 여기서 거른다.
		// 그때는 주소와 목록을 건드리지 않는다. 앞뒤 공백, 괄호, = 의 앞뒤 공백은 서버가 받으므로 막지 않는다.
		// = 앞에 다른 것이 붙은 식(NOT NOT src_ip=…)은 서버가 받더라도 여기서 걸러진다. 안내하는 꼴이 아니다.
		const at = (params.group || "").indexOf("=");
		if (params.group && !(format.searchable(params.group.slice(0, Math.max(at, 0)).replace(/[\s(]/g, "")) && params.group.slice(at + 1).replace(/[\s)]/g, ""))) {
			wrongGroup();
			$("#alerts-group").trigger("focus");
			return;
		}
		asked = true;
		MiniSIEM.go("alerts", params);
	}

	// 그룹 조건을 읽지 못했으면(error가 없으면 화면이 걸렀다) 입력란의 오류로 보이고 참을 돌려준다. 0건이 아니라 조회하지 않은 것이다.
	function wrongGroup(error, edited) {
		if (error && error.status !== 400 || error && !(error.details.errors || []).some(function ({ field }) { return field === "group"; })) return false;
		if (edited) return true;
		$("#alerts-group").attr({ "aria-invalid": "true", "aria-describedby": "alerts-group-hint alerts-group-error" });
		// 서버의 까닭은 영어라 적지 않는다. 거부되는 까닭을 모두 담은 글 하나를 쓴다.
		$("#alerts-group-error").empty().append($("<p>").addClass("field-error").append($("<b>").text("그룹: 조회하지 않았습니다"),
			$("<span>").text(" 필드=값 하나로 적으세요. 예: src_ip=203.0.113.5. 필드 이름은 소문자이고 값이 비면 안 되며, 묶을 수 있는 필드만 됩니다.")));
		return true;
	}

	function ruleOption(id) { return $("#alerts-rule").children().filter(function () { return this.value === id; }); }

	// 고른 값을 건드리지 않고 규칙을 더하거나 이름만 바꾼다.
	function addRule(id, name) {
		if (!id) return;
		let $option = ruleOption(id);
		if (!$option.length) $option = $("<option>").val(id).appendTo("#alerts-rule");
		$option.text(format.clip(name));
	}

	function readRules() {
		if (rulesRead) return;
		rulesRead = true;
		const { signal } = leaving;
		api.request("GET", "/rules", { signal: signal }).then(function ({ items }) {
			if (signal.aborted) return;
			$("#alerts-rule-note").prop("hidden", true);
			for (const rule of items) addRule(rule.id, rule.name);
			unapplied.draw(); // 앞의 조건에 적은 규칙의 이름이 바뀐다.
		}, function () {
			if (signal.aborted) return;
			rulesRead = false;
			$("#alerts-rule-note").prop("hidden", false);
		});
	}

	// ---- 목록 ----

	// cursor가 있으면 지금 목록에 이어 붙인다.
	function load(cursor) {
		if (listing) listing.abort();
		const { signal } = listing = new AbortController();
		readRules();
		// 눌렀던 버튼이 사라지므로 focus를 옮겨 둔다.
		if ([$error[0], $results[0]].some(function (el) { return el.contains(document.activeElement); })) $status.trigger("focus");
		$error.empty();
		$more.empty();
		$status.text("불러오는 중…");
		if (!cursor) $results.attr("aria-busy", "true").prop("inert", true); // 이전 목록은 흐리게 남기고 누를 수 없게 한다.

		const params = new URLSearchParams(filter.query);
		params.append("page_size", PAGE_SIZE);
		if (cursor) params.append("cursor", cursor);
		const { form } = filter;
		api.request("GET", "/alerts?" + params, { signal: signal }).then(function (data) {
			if (signal.aborted) return;
			base = form;
			unapplied.draw();
			found = data.group || "";
			// 주소로 바로 열면 상세가 목록보다 먼저 올 수 있다. 사용자가 찾는 값을 건드리지 않았으면 그때 좁힌다.
			if (found && rolled && !view.find && !view.touched) {
				// 그사이 글을 쓰고 있거나 이미 내려가 읽고 있으면 자리를 옮기지 않는다.
				const busy = $(document.activeElement).is("#alert-assignee, #alert-note") || $drawer[0].scrollTop > 0;
				view.find = found;
				$("#alert-groups-find").val(found);
				keepWork(drawGroups);
				if (!busy) jump("alert-groups-title", false);
			}
			const rows = data.items.map(row);
			if (cursor) $list.append(rows);
			else $list.empty().append(rows);
			settle();
			point();
			count = $list.children().length;
			$status.text((data.next_cursor ? "앞 " + format.count(count) + "건 표시 · 더 있음" : "Alert " + format.count(count) + "건") +
				(found && " · 그룹 " + format.clip(found)) + " · " + format.readAt());
			if (!count) {
				$more.append($("<p>").addClass("empty").text(filter.query.toString() ?
					"조건에 맞는 Alert가 없습니다. 조건을 줄여 보세요." : "만들어진 Alert가 없습니다. 켜진 규칙이 이벤트를 탐지하면 여기에 나타납니다."));
			}
			if (data.next_cursor) $more.append(button("더 보기").on("click", function () { load(data.next_cursor); }));
			// 기다리는 동안 사용자가 다른 곳으로 옮긴 focus는 가져오지 않는다.
			if (cursor && rows.length && document.activeElement === $status[0]) rows[0].find("a").trigger("focus");
		}, function (error) {
			if (signal.aborted) return;
			if (!cursor) {
				$list.empty();
				base = null; // 앞의 목록이 화면에 없으므로 비교할 것도 없다.
				unapplied.draw();
			}
			settle();
			point();
			if (error.status === 400) $("#time-range").empty(); // 이 기간으로 조회하지 못했다.
			// 화면이 거르지 못했거나 주소로 바로 온 틀린 그룹 조건이다. 0건이 아니라 조회하지 않은 것이다.
			// 답을 기다리는 사이 그룹 값을 고쳤으면 고친 값에 오류를 붙이지 않는다.
			const wrong = !cursor && wrongGroup(error, $("#alerts-group").val() !== (params.get("group") || ""));
			if (wrong) $status.text("조회하지 않았습니다.");
			// 그룹만 틀렸으면 입력란의 오류가 다 말했다. 다른 조건도 틀렸으면 그것은 아래 상자로 보인다.
			if (wrong && error.details.errors.length === 1) return;
			if (wrong) error = { ...error, details: { ...error.details, errors: error.details.errors.filter(function ({ field }) { return field !== "group"; }) } };
			else $status.text(cursor ? "앞 " + format.count(count) + "건 표시 · 나머지를 읽지 못했습니다." : "목록을 읽지 못했습니다.");
			// 조건의 오류는 그대로 다시 보내도 결과가 같다.
			const $box = format.errorBox(error, error.status === 400 ? null : function () { load(cursor); });
			if (error.details.errors) {
				$box.children("p").after($("<ul>").append(error.details.errors.map(function ({ field, message }) {
					return $("<li>").text((field ? field + ": " : "") + message);
				})));
			}
			$error.append($box);
		});
	}

	function settle() { $results.removeAttr("aria-busy").prop("inert", false); }

	function row(alert) {
		return $("<li>").attr("data-id", alert.id).append(
			$("<span>").addClass("recent-time").text(format.time(alert.created_at).slice(0, 19)),
			format.severity(alert.severity),
			$("<a>").attr({ href: "#/alerts?" + new URLSearchParams([...new URLSearchParams(filter.key), ["id", alert.id]]), "aria-haspopup": "dialog" })
				.text(format.clip(alert.title)),
			owner($("<span>").addClass("alert-owner"), alert.assignee),
			format.alertState(alert.status),
			$("<span>").addClass("number").text(sizeText(alert)),
			$("<span>").addClass("alert-sub").append(
				$("<span>").addClass("alert-assignee").text(assigneeText(alert.assignee)),
				$("<b>").addClass("alert-new").text(newText(alert)),
				// 제목에는 "17개"뿐이라 왜 나왔는지 알 수 없다.
				$("<span>").addClass("alert-match mono").text(found && alert.group_count ? format.clip(found) + " 포함" : ""),
				Object.keys(UNSAVED).map(function (kind) { return $("<span>").addClass("alert-draft").attr("data-kind", kind).text(unsaved(kind, alert.id)); })));
	}

	function unsaved(kind, id) { return KEPT[kind].has(id) ? UNSAVED[kind] : ""; }

	// 묶음 Alert의 event_count는 그룹마다 마지막으로 센 수의 합이라 전체 이벤트 수가 아니다. 목록에는 그룹 수를 적는다.
	function sizeText(alert) { return alert.group_count ? "그룹 " + format.count(alert.group_count) + "개" : "이벤트 " + format.count(alert.event_count) + "건"; }
	// 확인한 뒤에 더해진 그룹의 수. 아직 아무도 확인하지 않은 Alert(0)는 그 자체가 보지 않았다는 표시라 세지 않는다.
	function fresh(alert) { return alert.confirmed_group_count ? Math.max(0, alert.group_count - alert.confirmed_group_count) : 0; }
	function newText(alert) { return fresh(alert) ? "＋ 새 그룹 " + format.count(fresh(alert)) + "개" : ""; }

	// 상세에서 안 값으로 줄을 맞춘다. 그룹이 늘면 제목과 수가 바뀐다.
	function rowGroups(alert) {
		const $row = rowOf(alert.id);
		if (!alert.group_count || !$row.length) return;
		$row.children("a").text(format.clip(alert.title));
		$row.children(".number").text(sizeText(alert));
		$row.find(".alert-new").text(newText(alert));
	}

	// 저장하지 않은 글이 어느 Alert에 있는지 줄에 보인다.
	function mark(id) {
		rowOf(id).find(".alert-draft").each(function () { $(this).text(unsaved(this.dataset.kind, id)); });
	}

	// 입력란은 줄바꿈 같은 것을 바꾼다. 저장된 이름이 입력란에서 어떻게 보이는지로 견준다.
	function shownAs(name) { return $("<input>").val(name || "").val(); }

	function assigneeText(name) { return name && "담당자 " + name; }

	// 넓은 화면의 담당자 칸. 없으면 "없음"을 적어 비어 보이지 않게 한다.
	// 열 이름은 낭독기에 숨겨 두어, 칸마다 "담당자"를 붙여 읽힌다.
	function owner($el, name) {
		return $el.empty().append($("<span>").addClass("visually-hidden").text("담당자 "), document.createTextNode(name || "없음"))
			.toggleClass("absent", !name).attr("title", name || null);
	}

	// 줄의 담당자는 칸과 아랫줄 두 곳에 있고 폭에 따라 하나만 보인다.
	function rowAssignee(id, name) {
		rowOf(id).find(".alert-assignee").text(assigneeText(name));
		owner(rowOf(id).find(".alert-owner"), name);
	}

	function rowOf(id) { return $list.children().filter(function () { return this.dataset.id === id; }); }

	// ---- 상세 ----

	function closeDetail() {
		const id = detailId;
		detailId = null; // close 이벤트가 주소를 바꾸지 않게 먼저 비운다.
		if (reading) reading.abort();
		if (rawing) rawing.abort();
		const active = document.activeElement, near = id && ($drawer[0].contains(active) || $list[0].contains(active));
		keepRow(function () { if ($drawer[0].open) $drawer[0].close(); }, id);
		point();
		// 보던 Alert의 줄로 돌아간다. ∧∨로 옮겼으면 처음 누른 줄이 아니다. 주소로 바로 열었으면 돌아갈 줄이 없다.
		// 목록을 다시 읽는 중이면 줄을 누를 수 없다(inert). 상태 글로 보낸다.
		if (near || id && document.activeElement === document.body) (!$results.prop("inert") && rowOf(id).find("a")[0] || $status[0]).focus();
	}

	// 옆 상세가 열리거나 닫히면 목록의 폭이 바뀌어 한 줄이던 줄이 두 줄이 되고 아래 줄이 움직인다.
	// 보던 줄이 화면의 같은 자리에 있게 그만큼 스크롤한다. 스크롤할 수 있는 범위 안에서만 맞는다.
	function keepRow(change, id) {
		const row = rowOf(id || detailId)[0], top = row && row.getBoundingClientRect().top;
		change();
		if (row) scrollBy({ top: row.getBoundingClientRect().top - top, behavior: "instant" });
	}

	// 연 줄의 표시와 상세 머리의 위치, 앞뒤 버튼을 맞춘다. 지금 목록에 없는 Alert이면 위치와 앞뒤 버튼이 없다.
	function point() {
		const $rows = $list.children(), at = $rows.index(rowOf(detailId));
		$list.find("[aria-current]").removeAttr("aria-current");
		$rows.eq(at).find("a").attr("aria-current", at < 0 ? null : "true");
		const where = at < 0 ? "" : (at + 1) + " / " + $rows.length;
		if ($("#alert-position").text() !== where) $("#alert-position").text(where); // 같은 값을 다시 넣으면 다시 읽는 낭독기가 있다.
		$("#alert-prev").prop({ hidden: at < 0, disabled: at <= 0 });
		$("#alert-next").prop({ hidden: at < 0, disabled: at < 0 || at === $rows.length - 1 });
	}

	// 기다리는 동안 입력을 시작했거나 상세 밖(필터, 목록, 메뉴)으로 갔으면 focus를 가져오지 않는다. 옆 상세에서는 밖을 쓸 수 있다.
	function focusUnlessTyping($el) {
		const active = document.activeElement;
		// 방금 닫힌 로그인 창의 입력란이 잠시 focus를 가진 채 남는다. 보이지 않는 요소의 focus는 없는 것과 같다. 두면 body로 사라진다.
		if (active === document.body || !active.checkVisibility() || $drawer[0].contains(active) && !$(active).is("#alert-assignee, #alert-note, #alert-groups-find, #alert-groups-order")) $el.trigger("focus");
	}

	// 본문은 담당자와 메모의 위에 있다. 그 높이가 바뀌어도 보던 담당자와 메모가 제자리에 있게 한다.
	// 맨 위에 있었거나 아직 본문을 보고 있었으면 그대로 둔다.
	// force면 맨 위에 있어도 맞춘다. 보고 있었는지를 돌려준다.
	function keepWork(change, force) {
		const dialog = $drawer[0], form = $("#alert-assignee-form")[0];
		const top = function () { return form.getBoundingClientRect().top; };
		const before = top(), seen = !form.hidden && (force || dialog.scrollTop > 0 && before < dialog.getBoundingClientRect().bottom);
		change();
		if (seen && !form.hidden) dialog.scrollTop += top() - before;
		return seen;
	}

	// 열어 둔 Alert를 다시 읽을 때는 입력하던 담당자와 메모, 그 결과의 안내를 그대로 둔다.
	// 앞의 본문도 읽는 동안 누를 수 없게만 하고 둔다. 먼저 비우면 상세가 짧아져 스크롤이 맨 위로 튄다.
	// $failed는 앞의 상태 변경이 실패한 안내다.
	function openDetail(id, notice, $failed) {
		const same = id === detailId;
		// 그룹을 찾던 입력란은 본문과 함께 다시 만들어진다. 읽는 동안 focus를 "불러오는 중"의 글에 두었다가 돌려준다.
		// body로 가면 Esc가 듣지 않고, 버튼에 두면 치던 Enter나 Space가 그것을 누른다.
		const back = same && $(document.activeElement).filter("#alert-groups-find, #alert-groups-order").attr("id");
		if (!same) stay = false;
		const keep = same ? function (change) { return keepWork(change, stay); } : function (change) { change(); };
		if (!same) startWork(id);
		detailId = id;
		current = null;
		behind = false;
		drawSending();
		if (reading) reading.abort();
		const { signal } = reading = new AbortController();
		grouping = null; // 앞의 Alert의 그룹 읽기다.
		keep(function () {
			if (!same) $("#alert-title").text("Alert 상세"); // 제목이 여러 줄이었으면 머리의 높이도 바뀐다. 같은 Alert를 다시 읽는 동안에는 둔다.
			if ($failed) $failed.detach(); // empty는 버튼의 동작까지 지운다.
			$state.empty().append(notice ? $("<p>").addClass("notice").text(notice) : null, $failed, $("<p>").attr({ role: "status", tabindex: -1 }).text("Alert를 불러오는 중…"));
			$body.prop("inert", same);
			if (!same) $body.empty();
		});
		keepRow(function () {
			if (!$drawer[0].open) side.show();
			point();
		});
		const to = from && from.id === id && !from.el.disabled && ($drawer[0].contains(from.el) || !$drawer[0].matches(":modal")) ? from.el : null;
		from = null;
		// 눌렀던 버튼은 위에서 사라졌다.
		if (back) $state.children("[role=status]").trigger("focus");
		else if (same) focusUnlessTyping($("#alert-close"));
		// 옆 상세에서 마우스로 누르면 focus를 줄에 둔다. 줄을 차례로 눌러 보는 흐름을 끊지 않는다. ∧∨는 그 버튼에 둔다.
		else if (to) to.focus({ preventScroll: true });
		else $("#alert-close").trigger("focus");
		if (!same) $drawer[0].scrollTop = 0; // 다른 Alert는 맨 위에서 시작한다.
		if (to && $drawer[0].contains(to)) rowOf(id)[0].scrollIntoView({ block: "nearest" });
		api.request("GET", "/alerts/" + encodeURIComponent(id), { signal: signal }).then(function (alert) {
			if (signal.aborted) return;
			keep(function () {
				$("#alert-title").text(format.clip(alert.title));
				if ($failed) $failed.detach();
				// 그룹은 서버가 준 순서(최근에 더해진 순)다. 앞의 것이 새 그룹이다.
				const groups = alert.groups || [];
				if (alert.status === "closed") refused = null; // 다른 곳에서 닫았다. "다시 누르세요"라고 할 것이 없다.
				// 닫지 못해 받은 그룹은 다시 읽은 뒤에도 "새로"다. 그 뒤에 더해진 것은 그 앞에 있다.
				rolled = alert.group_count ? { alert: alert, groups: groups } : null;
				rowGroups(alert);
				// 주소로 바로 열면 startWork가 목록보다 먼저라 찾은 값을 몰랐다. 사용자가 건드리지 않았으면 지금 좁힌다(읽지 못해 다시 시도한 때에도).
				if (found && !view.find && !view.touched) view.find = found;
				drawState(alert, notice);
				$state.append($failed);
				drawWork(alert);
				drawBody(alert);
			});
			if (back && document.activeElement === document.body) $("#" + back).trigger("focus");
			// 그룹으로 찾은 목록에서 처음 열었으면 그 그룹의 줄이 보이게 한다.
			if (!same && rolled && view.find) jump("alert-groups-title", false);
			stay = false;
			if (behind) readWork(id);
		}, function (error) {
			if (signal.aborted) return;
			const again = error.status === 400 || error.status === 404 ? null : function () { openDetail(id, notice, $failed); };
			// 본문이 비면 상세가 짧아져 맨 위로 간다. 다시 시도해 본문이 돌아와도 담당자와 메모가 밀려나지 않게 기억한다.
			stay = keep(function () {
				$body.prop("inert", false).empty(); // 읽지 못했으면 앞의 값을 지금 값처럼 두지 않는다.
				$state.children("[role=status]").remove();
				$state.append(format.errorBox(error, again).attr("role", "alert"));
			});
			if (back && document.activeElement === document.body) $("#alert-close").trigger("focus");
		});
	}

	function drawState(alert, notice) {
		const changing = sending.has("status" + alert.id); // 바꾸는 중에 다시 읽었다.
		format.alertState(alert.status, rowOf(alert.id).find(".alert-status"));
		$state.empty().append(
			$("<p>").attr({ id: "alert-notice", role: "status", tabindex: -1 }).addClass("notice").text(changing ? CHANGING : notice || ""),
			$("<div>").attr("id", "alert-glance"),
			$("<div>").addClass("actions").append(
				(NEXT[alert.status] || []).map(function (status) {
					return button(format.alertStatus(status) + "으로 변경").prop("disabled", changing).on("click", function () { setStatus(alert, status); });
				})),
			!alert.group_count ? null : $("<p>").addClass("note").attr("id", "alert-groups-note").text(groupsNote(alert)));
		if (grownCount()) $state.children(".actions").before(grownBox());
		Object.assign(glance, { status: alert.status, groups: alert.group_count, fresh: shownFresh() });
		drawGlance();
	}

	function groupsNote(alert) {
		return "상태를 바꾸면 이 Alert의 그룹 " + format.count(alert.group_count) +
			"개를 확인한 것으로 남깁니다. 닫으면 이미 든 그룹은 억제가 끝날 때까지 다시 나오지 않고, 새로 걸린 그룹은 새 Alert가 됩니다.";
	}

	// 상세 안만 옮긴다. scrollIntoView는 뒤의 문서까지 옮겨 목록에서 보던 줄을 잃는다.
	// 붙어 있는 머리와 안내에 가리지 않게 상세의 scroll-padding-top만큼 아래에 둔다.
	function jump(id, focus) {
		const el = document.getElementById(id), dialog = $drawer[0];
		if (!el) return;
		dialog.scrollTop += el.getBoundingClientRect().top - dialog.getBoundingClientRect().top - (parseFloat(getComputedStyle(dialog).scrollPaddingTop) || 0);
		if (focus !== false) el.focus({ preventScroll: true });
	}

	// 맨 위의 한 줄: 상태 · 담당자 · 근거 · 메모. 읽기만 하고, 누르면 상세 안의 그 자리로 간다. 주소는 바꾸지 않는다.
	// 저장의 결과를 모르는 동안에는 마지막으로 읽은 값이 남는다.
	function drawGlance() {
		const to = function (id, ...content) { return button("").addClass("value").append(content).on("click", function () { jump(id); }); };
		const { status, assignee, ids, events, notes, groups } = glance;
		// 저장한 뒤에 다시 그린다. 이 줄의 버튼에 있던 focus를 잃으면 body로 가서 Esc가 상세를 닫지 못한다.
		const $glance = $("#alert-glance"), focused = $glance.children("button").index(document.activeElement);
		$glance.empty().append(
			format.alertState(status, $("<b>")), // 목록과 같은 표시
			ids === undefined ? null : [
				to("alert-assignee-title", "담당자 ", assignee ? $("<span>").addClass("glance-name").text(assignee) : "없음"),
				groups ? to("alert-groups-title", "그룹 " + format.count(groups) + "개" + (glance.fresh ? " (새 그룹 " + format.count(glance.fresh) + ")" : "")) : null,
				// 묶음 Alert의 event_count는 합이라 근거와 견줄 수가 아니다.
				to("alert-evidence-title", "근거 " + format.count(ids) + "건" + (!groups && events > ids ? "(이벤트 " + format.count(events) + "건 중)" : "")),
				to("alert-notes-title", "메모 " + format.count(notes) + "건")]);
		if (focused >= 0) ($glance.children("button")[focused] || $("#alert-close")[0]).focus({ preventScroll: true });
	}

	const CHANGING = "상태를 바꾸는 중…";

	// 바꾸는 요청은 상세를 닫아도 취소하지 않는다. 이미 반영됐을 수 있기 때문이다.
	// 묶음 Alert는 화면에서 본 그룹 수를 함께 보낸다. 서버가 그 수를 확인한 것으로 남기고, 닫을 때 수가 다르면 닫지 않는다.
	// confirming이면 조사 중인 Alert에 같은 상태를 다시 보내 새 그룹만 확인한다.
	function setStatus(alert, status, confirming) {
		if (rolled && rolled.alert.id === alert.id) alert = rolled.alert; // 버튼을 그린 뒤에 그룹만 다시 읽었을 수 있다. 보내는 수는 지금 목록의 수다.
		const { signal } = reading;
		const done = confirming ? "새 그룹을 확인했습니다. 상태는 그대로입니다." : "상태를 바꿨습니다.";
		$state.find(".error-box").remove();
		$state.find(".actions button").add("#alert-confirm").prop("disabled", true);
		$("#alert-notice").text(confirming ? "새 그룹을 확인하는 중…" : CHANGING).trigger("focus");
		// 바꾸기 전에 보낸 그룹 읽기의 답은 쓰지 않는다. 바꾼 뒤에 다시 읽는다. 바꾸지 못하면 읽지 못한 채로 남으므로 그렇게 적어 둔다.
		if (grouping && rolled) rolled.unread = rolled.unread || 1;
		grouping = null;
		sending.add("status" + alert.id);
		const body = alert.group_count ? { status: status, group_count: alert.group_count } : { status: status };
		api.request("PATCH", "/alerts/" + alert.id + "/status", { body: body }).then(function (changed) {
			sending.delete("status" + alert.id);
			MiniSIEM.refresh();
			format.alertState(changed.status, rowOf(alert.id).find(".alert-status"));
			rowGroups(changed); // 목록의 줄은 서버의 수다.
			if (refused && refused.id === alert.id) refused = null; // 더해진 그룹까지 본 수로 바꿨다.
			if (detailId !== alert.id) return;
			// 그사이 다시 읽은 것은 바꾸기 전의 값일 수 있다.
			if (signal.aborted) return openDetail(alert.id, done);
			if (!rolled) drawState(changed, done);
			else {
				// 누르는 사이 더해진 그룹은 갖고 있는 목록에 없다. 읽을 때까지 수는 목록의 것으로 둔다. 그동안 다시 눌러도 보지 못한 그룹을 본 것으로 보내지 않는다.
				Object.assign(rolled, { alert: { ...rolled.alert, ...changed, group_count: alert.group_count }, unread: 0 });
				keepWork(function () {
					drawState(rolled.alert, done);
					drawGroups();
				});
				if (changed.group_count > alert.group_count) readGroups();
			}
			focusUnlessTyping($(confirming ? "#alert-groups-title" : "#alert-notice"));
		}, function (error) {
			sending.delete("status" + alert.id);
			// 닫지 못했으면 보낸 수를 적어 둔다. 거절(409)만이 아니라 답을 잃은 때(다시 로그인, 500, 끊김)에도 그사이 더해진 그룹이
			// 다시 읽은 뒤 상자와 "새로"로 보인다. 늘지 않았으면 아무것도 보이지 않는다. 이미 적혀 있으면 처음 것을 둔다.
			if (status === "closed" && alert.group_count && detailId === alert.id && !(refused && refused.id === alert.id)) refused = { id: alert.id, from: alert.group_count };
			if (error.status === 409) MiniSIEM.refresh();
			if (error.code === "groups_changed" && error.details.alert) return grown(alert, error.details.alert, error.details.groups || [], signal);
			const failed = format.errorBox({ ...error, title: (confirming ? (error.unsure ? "새 그룹이 확인되었는지 알 수 없음: " : "새 그룹을 확인하지 못함: ") :
				error.unsure ? "상태가 바뀌었는지 알 수 없음: " : "상태를 바꾸지 못함: ") + format.clip(alert.title) });
			if (detailId !== alert.id) return MiniSIEM.report(failed); // 상세를 닫은 뒤다.
			if (error.status === 409) {
				openDetail(alert.id, "상태를 바꾸지 않았습니다. 다른 곳에서 먼저 바뀌어 지금 상태를 다시 읽었습니다.");
				return;
			}
			const $box = failed.attr("role", "alert");
			$box.append(button("Alert 다시 읽기").on("click", function () { openDetail(alert.id); }));
			if (signal.aborted) return openDetail(alert.id, "", $box);
			drawState(rolled && rolled.alert.id === alert.id ? rolled.alert : alert, "");
			$state.append($box);
			if (rolled) keepWork(drawGroups); // "새 그룹 확인"을 다시 누를 수 있게 한다.
			focusUnlessTyping($box.children("button"));
		});
	}

	// 닫는 사이에 그룹이 늘어 닫지 않았다. 확인 창을 띄우지 않고 그 자리에서 더해진 그룹을 보인 뒤 같은 버튼을 한 번 더 누르게 한다.
	// 다른 곳에서 상태를 바꾼 409와 다르다. 상태는 그대로이고 다시 누를 때는 응답에 든 수를 보낸다.
	function grown(alert, now, added, signal) {
		rowGroups(now);
		if (detailId !== alert.id) { // 상세를 닫은 뒤다.
			return MiniSIEM.report(format.errorBox({ title: grownTitle(alert.group_count, now.group_count), message: format.clip(alert.title) + " · Alert를 다시 열어 더해진 그룹을 확인한 뒤 닫으세요." }));
		}
		grouping = null; // 거절보다 먼저 보낸 그룹 읽기의 답이 늦게 와 수를 되돌리지 않게 한다.
		// 더해진 그룹은 상자에 모두 있다. 아래 목록의 찾는 값과 순서는 사용자가 둔 그대로다.
		// 그사이 다시 읽었으면 다시 읽은 값으로 그린다. 상자는 drawState가 그린다.
		if (!rolled || rolled.alert.id !== alert.id || signal.aborted) return openDetail(alert.id);
		const keys = new Set(added.map(function (group) { return group.group_key; }));
		Object.assign(rolled, { alert: { ...rolled.alert, ...now }, unread: 0, // 보낸 수 뒤의 그룹을 모두 받았다.
			groups: added.concat(rolled.groups.filter(function (group) { return !keys.has(group.group_key); })) });
		keepWork(function () {
			drawState(rolled.alert, "");
			drawGrown();
		});
		focusUnlessTyping($state.children(".alert-grown"));
	}

	// 그룹이 더해지면 제목, 합, 기간, 관련 검색의 기간도 달라진다. 옛 기간으로 찾으면 더해진 그룹의 이벤트가 빠진다.
	// 닫기가 거절됐을 때와 그룹만 다시 읽었을 때 함께 쓴다. 상태 자리는 건드리지 않는다.
	function drawGrown() {
		const { alert } = rolled, $related = $("#alert-related"), held = $related.has(document.activeElement).length;
		$("#alert-title").text(format.clip(alert.title));
		$("#alert-sum").text(sumText(alert));
		$("#alert-first").text(format.time(alert.first_seen));
		$("#alert-last").text(format.time(alert.last_seen));
		// 규칙을 아직 읽는 중이면 그쪽이 그린다.
		if ("rule" in rolled) $related.empty().append(related(alert, rolled.rule));
		if (held) $related.find("a, button").first().trigger("focus");
		drawGroups();
	}

	// 규칙이 늦게 오거나 그룹만 다시 읽으면 상자의 내용이 달라진다. 다시 그리되 focus와 스크롤 자리를 지킨다.
	function redrawGrownBox() {
		const $old = $state.children(".alert-grown"), at = $old.find("*").addBack().index(document.activeElement);
		if (!$old.length) return;
		const $box = grownBox(), top = $old.children("ul").scrollTop();
		$old.replaceWith($box);
		$box.children("ul").scrollTop(top);
		if (at >= 0) ($box.find("*").addBack()[at] || $box[0]).focus({ preventScroll: true });
		if (at >= 0 && document.activeElement === document.body) $box.trigger("focus");
	}

	function grownTitle(from, to) {
		return "닫지 않았습니다. 누르는 사이 그룹 " + format.count(to - from) + "개가 더해졌습니다 (" + format.count(from) + "개 → " + format.count(to) + "개)";
	}

	// 닫지 못한 뒤에 더해진 그룹의 수다. 지금 목록의 앞에서 이만큼이 그것이다. "보내는 수 = from + 이 수"가 늘 참이다.
	function grownCount() {
		return refused && rolled && refused.id === rolled.alert.id ? Math.max(0, rolled.alert.group_count - refused.from) : 0;
	}

	// 더해진 그룹을 모두 이 상자에 담는다. 아래 목록에 맡기면 그 목록이 좁혀져 있을 때 보지 못한 채 다시 눌러 닫는다.
	function grownBox() {
		const added = rolled.groups.slice(0, grownCount());
		const $added = $("<ul>").addClass("groups plain-list").append(added.map(function (group) { return groupItem(group, true); }));
		if (added.length > ADDED_SHOWN) $added.addClass("grown-all").attr({ tabindex: 0, "aria-label": "더해진 그룹" });
		return $("<div>").addClass("error-box alert-grown").attr({ role: "alert", tabindex: -1 }).append(
			$("<p>").append($("<b>").text(grownTitle(refused.from, rolled.alert.group_count))),
			$added,
			$("<p>").text("확인한 뒤 \"닫힘으로 변경\"을 다시 누르세요. 그룹이 계속 더해지는 동안에는 닫지 말고 잦아든 뒤에 닫는 편이 낫습니다."));
	}

	// 상태를 바꾸는 사이 더해진 그룹을 읽는다. 상세를 다시 그리지 않고 그룹과 그 수만 바꾼다.
	// 잠그지도, focus를 옮기지도 않으므로 쓰던 글이 끊기지 않는다. 읽지 못하면 목록은 두고 다시 읽는 버튼을 보인다.
	function readGroups() {
		const { id } = rolled.alert, { signal } = reading, mine = grouping = {};
		api.request("GET", "/alerts/" + encodeURIComponent(id), { signal: signal }).then(function ({ title, event_count, first_seen, last_seen, group_count, confirmed_group_count, groups }) {
			if (signal.aborted || mine !== grouping) return;
			grouping = null;
			// 상태와 담당자는 받지 않는다. 그것은 상태를 바꾼 답과 다시 읽기가 정한다.
			Object.assign(rolled, { groups: groups || [], unread: 0, alert: { ...rolled.alert, title: title, event_count: event_count, first_seen: first_seen, last_seen: last_seen,
				group_count: group_count, confirmed_group_count: confirmed_group_count } });
			keepWork(function () {
				rowGroups(rolled.alert);
				$("#alert-groups-note").text(groupsNote(rolled.alert));
				Object.assign(glance, { groups: group_count, fresh: shownFresh() });
				drawGlance();
				redrawGrownBox();
				drawGrown();
			});
		}, function () {
			if (signal.aborted || mine !== grouping) return;
			grouping = null;
			rolled.unread = (rolled.unread || 0) + 1; // 둘째부터는 다시 읽지 못한 것이다.
			keepWork(drawGroups);
		});
	}

	// ---- 담당자와 메모 ----

	function startWork(id) {
		rolled = null;
		refused = null;
		view = { all: false, find: found || "", order: "added" };
		$drawer.find(".alert-work").prop("hidden", true);
		for (const kind of Object.keys(WORK)) {
			$("#alert-" + kind + "-status").text(sending.has(kind + id) ? WORK[kind].saving : "");
			$("#alert-" + kind + "-error").empty();
		}
		glance = {};
		opened.clear();
		raws.clear();
		if (rawing) rawing.abort();
		rawing = new AbortController();
		const edit = edits.get(id);
		restored = !!edit;
		stored = undefined;
		$("#alert-assignee").val(edit ? edit.value : "");
		$("#alert-note").val(drafts.get(id) || "");
	}

	function drawWork(alert) {
		current = alert;
		Object.assign(glance, { ids: alert.evidence_event_ids.length, events: alert.event_count });
		drawAssignee(alert.assignee);
		$drawer.find(".alert-work").prop("hidden", false);
		$drawer.find(".alert-unread").remove(); // 이번에는 읽었다.
		$("#alert-notes").empty();
		drawNotes(alert.notes);
		drawSending();
	}

	// 상태의 안내와 근거는 두고 담당자와 메모만 다시 읽는다. 읽는 동안 저장이 끝나면 한 번 더 읽는다.
	function readWork(id) {
		const { signal } = reading, before = current;
		current = null;
		behind = false;
		drawSending();
		api.request("GET", "/alerts/" + id, { signal: signal }).then(function (alert) {
			if (signal.aborted) return;
			drawWork(alert);
			if (behind) readWork(id);
		}, function (error) {
			if (signal.aborted) return;
			current = before;
			behind = true;
			drawSending();
			$drawer.find(".alert-unread").remove();
			$("#alert-note-error").append(format.errorBox({ ...error, title: "저장했지만 담당자와 메모를 다시 읽지 못함" }, function () {
				$(this).parent().remove();
				focusUnlessTyping($("#alert-note-status"));
				if (current) readWork(id); // 아니면 이미 읽는 중이다.
			}).addClass("alert-unread"));
		});
	}

	// 서버는 앞뒤 공백을 빼고 저장한다. 공백만 다르면 같은 값이다.
	function same(value, name) { return value.trim() === shownAs(name).trim(); }
	function unknown(id) { return sending.has("assignee" + id) || unsure.has(id); }

	function drawAssignee(name) {
		rowAssignee(detailId, name);
		glance.assignee = name;
		drawGlance();
		$("#alert-assigned").text(name || "(없음)");
		const edit = edits.get(detailId), sent = unsure.get(detailId), $told = $("#alert-assignee-status");
		if (!sending.has("assignee" + detailId)) unsure.delete(detailId);
		// 되살렸다는 글에 적은 이름이 굵은 글과 달라지면 지운다.
		if (!restored && stored !== name && $told.text().startsWith(RESTORED)) $told.empty();
		stored = name;
		if (!edit) $("#alert-assignee").val(name);
		else if (same(edit.value, name) && !unknown(detailId)) edits.delete(detailId); // 저장됐거나 다른 곳에서 같은 값으로 바뀌었다.
		else {
			if (sent !== undefined && same(sent, name)) edit.saved = name; // 결과를 모르던 내 저장이 들어갔다. 다른 곳에서 바꾼 것이 아니다.
			// 고치던 값은 남긴다. 저장된 값은 위의 굵은 글이다. 되살렸으면 알리고, 그사이 저장된 값이 바뀌었으면 그 이름을 글로 적는다.
			if (restored && !sending.has("assignee" + detailId)) {
				$told.text(RESTORED + (edit.saved === undefined || edit.saved === name ? "" :
					name ? " 그사이 다른 곳에서 담당자가 바뀌었습니다. 지금 저장된 담당자는 " + name + "입니다." : " 그사이 다른 곳에서 담당자가 없어졌습니다. 지금은 담당자가 없습니다."));
			}
			edit.saved = name;
		}
		restored = false;
		mark(detailId);
	}

	function drawNotes(notes) {
		const $notes = $("#alert-notes").append(notes.map(function (note) {
			return $("<li>").append($("<small>").text(format.time(note.created_at)), $("<p>").text(note.body));
		}));
		$notes.prop("hidden", !$notes.children().length);
		$notes[0].scrollTop = $notes[0].scrollHeight; // 새 메모가 아래에 있다.
		glance.notes = $notes.children().length;
		drawGlance();
	}

	function drawSending() {
		for (const kind of Object.keys(WORK)) {
			$("#alert-" + kind + "-form button").prop("disabled", !current || sending.has(kind + detailId));
		}
	}

	// 상태 변경처럼 상세를 닫아도 취소하지 않는다.
	async function save(kind) {
		const work = WORK[kind], alert = current, { signal } = reading;
		const value = $("#alert-" + kind).val();
		$("#alert-" + kind + "-error").empty();
		focusUnlessTyping($("#alert-" + kind + "-status").text(work.saving));
		sending.add(kind + alert.id);
		drawSending();
		let saved, failed;
		try {
			saved = await api.request(work.method, "/alerts/" + alert.id + work.path, { body: { [work.field]: value } });
		} catch (error) { failed = error; }
		sending.delete(kind + alert.id);
		drawSending();
		const here = detailId === alert.id; // 닫았다가 다시 열었어도 그 자리에 알린다.
		if (failed) {
			const edit = kind === "assignee" && edits.get(alert.id);
			if (edit && failed.unsure) unsure.set(alert.id, value);
			else if (edit && !unsure.has(alert.id) && edit.saved !== undefined && same(edit.value, edit.saved)) edits.delete(alert.id); // 거부됐고 입력란은 앞의 값이다.
			mark(alert.id);
			return showFailure(kind, alert, failed, here);
		}
		if (kind === "note" && drafts.get(alert.id) === value) drafts.delete(alert.id); // 기다리는 동안 다음 메모를 입력했을 수 있다.
		if (kind === "assignee") {
			rowAssignee(alert.id, saved.assignee);
			const edit = edits.get(alert.id);
			unsure.delete(alert.id);
			if (edit && same(edit.value, saved.assignee)) edits.delete(alert.id);
			else if (edit) edit.saved = saved.assignee; // 기다리는 동안 다시 고쳤으면 남긴다. 방금 저장한 값은 다른 곳에서 바꾼 것이 아니다.
			if (here) restored = false; // 다시 읽는 중이어도 저장했다는 글을 되살렸다는 글로 덮지 않는다.
		}
		mark(alert.id);
		if (!here) return;
		$("#alert-" + kind + "-status").text(work.saved);
		if (kind === "note" && $("#alert-note").val() === value) $("#alert-note").val("");
		// 그사이 다시 읽었거나 읽는 중이면 그 값에는 이 변경이 없을 수 있다.
		if (!current) return void (behind = true);
		if (signal.aborted || behind) return readWork(alert.id);
		if (kind === "note") drawNotes([saved]);
		else drawAssignee(saved.assignee);
	}

	function showFailure(kind, alert, error, here) {
		const work = WORK[kind];
		const $box = format.errorBox({ ...error, title: (error.unsure ? work.unsure : work.failed) + format.clip(alert.title) });
		for (const { message } of error.details.errors || []) $box.append($("<p>").text(message));
		if (error.unsure) $box.append($("<p>").text(work.check));
		if (!here) {
			if (kind === "note") $box.append($("<p>").text("입력한 메모는 남아 있습니다."));
			return MiniSIEM.report($box.append($("<a>").attr("href", format.link("alerts", { id: alert.id })).text("Alert 열기")));
		}
		$("#alert-" + kind + "-status").empty();
		if (error.unsure) $box.append(button("Alert 다시 읽기").on("click", function () { $box.remove(); openDetail(alert.id); }));
		$("#alert-" + kind + "-error").empty().append($box);
	}

	function fact(name, ...values) { return [$("<dt>").text(name), $("<dd>").append(values)]; }

	function drawBody(alert) {
		const $rule = $("<dd>").append($("<span>").text(alert.rule_name));
		const $related = $("<div>").attr("id", "alert-related");
		$body.prop("inert", false).empty().append(
			$("<dl>").append(
				fact("Alert 심각도", format.severity(alert.severity)),
				[$("<dt>").text("규칙"), $rule],
				// 묶음 Alert의 group_key는 그룹의 값이 아니라 group_by의 이름이다.
				alert.group_count ? fact("단위", $("<span>").text("규칙에 하나 · " + alert.group_key + " 값마다 센 그룹을 이 Alert에 모았습니다")) :
					fact("그룹", alert.group_key === "" ? $("<i>").text("(그룹 없음)") : $("<span>").addClass("mono").text(alert.group_key)),
				alert.summary ? fact("설명", $("<span>").text(alert.summary)) : [],
				fact("최초 탐지", $("<span>").addClass("mono").attr("id", "alert-first").text(format.time(alert.first_seen))),
				fact("최근 탐지", $("<span>").addClass("mono").attr("id", "alert-last").text(format.time(alert.last_seen))),
				alert.group_count ? fact("그룹별 최근 건수의 합", $("<span>").attr("id", "alert-sum").text(sumText(alert))) :
					fact("이벤트 수", $("<span>").text(format.count(alert.event_count) + "건")),
				fact("만든 시각", $("<span>").addClass("mono").text(format.time(alert.created_at)))),
			alert.group_count ? groupsPart() : null,
			$("<h3>").text("관련 이벤트 검색"), $related,
			$("<h3>").attr({ id: "alert-evidence-title", tabindex: -1 }).text("근거 이벤트"), evidence(alert));
		drawGroups();
		readRule(alert, $rule, $related);
	}

	// ---- 그룹 (묶음 Alert) ----

	function sumText(alert) {
		return format.count(alert.event_count) + "건 · 그룹마다 마지막으로 센 수를 더한 값입니다. 센 때가 서로 달라 전체 이벤트 수가 아닙니다.";
	}

	// 화면에 "새로"로 보이는 그룹의 수. 닫지 못한 뒤에 더해진 그룹은 확인한 적이 없는 Alert에서도 새로 보인다. 다시 읽어도 남는다.
	function shownFresh() { return rolled ? Math.max(fresh(rolled.alert), grownCount()) : 0; }

	// 서버가 준 순서로 모두 보이게 되돌린다. 사용자가 고른 것으로 쳐서(touched) 목록에서 찾던 값으로 다시 좁히지 않는다.
	function natural() {
		if (view) Object.assign(view, { order: "added", find: "", touched: true, rewind: true });
		$("#alert-groups-find").val("");
		$("#alert-groups-order").val("added");
	}

	// 틀만 만든다. 찾는 입력란을 다시 그리면 쓰던 글자의 자리를 잃으므로 도구는 한 번만 만들고 drawGroups가 나머지를 채운다.
	function groupsPart() {
		// "모두 보기"는 찾거나 순서를 바꿔도 풀리지 않는다. 목록의 내용이 바뀌므로 상자는 맨 위에서 시작한다.
		const again = function () { view.rewind = true; keepWork(drawGroups); };
		return $("<div>").attr("id", "alert-groups").append(
			$("<h3>").attr({ id: "alert-groups-title", tabindex: -1 }),
			$("<div>").attr("id", "alert-groups-new"),
			$("<div>").attr("id", "alert-groups-tools").addClass("actions").append(
				$("<label>").text("값으로 찾기 ").append($("<input>").attr({ id: "alert-groups-find", type: "text", autocomplete: "off", spellcheck: "false" }).addClass("mono")
					.val(view.find).on("input", function () { Object.assign(view, { find: this.value, touched: true }); again(); })),
				$("<label>").text("순서 ").append($("<select>").attr("id", "alert-groups-order").append(
					$("<option>").val("added").text("최근에 더해진 순"), $("<option>").val("events").text("이벤트 많은 순"))
					.val(view.order).on("change", function () { view.order = this.value; again(); }))),
			$("<p>").attr({ id: "alert-groups-count", role: "status" }).addClass("note"),
			$("<div>").attr("id", "alert-groups-list"),
			$("<div>").attr("id", "alert-groups-foot"));
	}

	function drawGroups() {
		if (!rolled || !$("#alert-groups").length) return;
		const { alert, groups } = rolled, added = shownFresh(), total = alert.group_count;
		// 금(새 그룹의 끝)은 서버가 준 순서로 모두 보일 때만 있다. 다른 순서나 찾는 중에는 새 그룹이 흩어져 다 봤는지 알 수 없다.
		const inOrder = view.order === "added" && !view.find;
		const confirmable = alert.status === "investigating" && alert.confirmed_group_count > 0 && added > 0;
		let list = groups.map(function (group, i) { return { group: group, isNew: i < added }; });
		if (view.find) {
			// 똑같은 값이 있으면 그것만 보인다(그룹으로 찾은 목록에서 열었을 때). 없으면 일부만 적어도 찾는다.
			const exact = list.filter(function ({ group }) { return group.group_key === view.find; });
			list = exact.length ? exact : list.filter(function ({ group }) { return group.group_key.includes(view.find); });
		}
		if (view.order === "events") list = list.slice().sort(function (a, b) { return b.group.event_count - a.group.event_count; });
		// 새 그룹이 10개를 넘어도 새 그룹은 모두 보인다. 금이 늘 그 끝에 있다. 찾은 결과도 자르지 않는다.
		const limit = view.find ? list.length : inOrder ? Math.max(GROUPS_SHOWN, added) : GROUPS_SHOWN;
		const shown = view.all ? list : list.slice(0, limit);
		// 규칙이나 상태의 응답으로 다시 그릴 때는 보던 자리와 focus가 남는다. 링크만 바뀌는데 목록은 새로 만든다.
		// 찾거나 순서를 바꾼 뒤(rewind)에는 다른 목록이므로 맨 위다.
		const $was = $("#alert-groups-list ul"), top = view.rewind ? 0 : $was.prop("scrollTop") || 0, active = document.activeElement;
		view.rewind = false;
		const inside = $("#alert-groups-new, #alert-groups-list, #alert-groups-foot").has(active).length > 0 || $was.is(active);
		const at = $(active).closest("#alert-groups-list li").attr("data-key"), was = { id: active.id, link: active.tagName === "A", box: $was.is(active), go: $(active).closest("#alert-groups-new").length > 0 };

		$("#alert-groups-title").text("그룹 · " + alert.group_key + " " + format.count(total) + "개" + (added ? " · 새 그룹 " + format.count(added) + "개" : ""));
		$("#alert-groups-new").empty().append(
			// 상태는 바뀌었는데 그사이 더해진 그룹을 읽지 못했다. 새 그룹이 올 자리(목록의 맨 위)에서 알린다. 목록 끝이면 화면 밖이다.
			!rolled.unread ? null : $("<p>").addClass("note").attr("role", "status").append($("<span>").addClass("state state-warning"),
				(rolled.unread > 1 ? "다시 읽지 못했습니다. " : "") + "그 사이 더해진 그룹을 읽지 못했습니다. 아래 목록과 수는 그 전의 것입니다. ",
				button("그룹 다시 읽기").on("click", function () { $("#alert-groups-title").trigger("focus"); readGroups(); })),
			!added || !alert.confirmed_group_count ? null : $("<p>").addClass("groups-new").append(
			$("<b>").text("새 그룹 " + format.count(added) + "개"), " · 마지막으로 확인한 " + format.count(alert.confirmed_group_count) + "개 뒤에 더해졌습니다. ",
			button("아래 목록으로").addClass("value").on("click", function () {
				// 찾는 중이거나 다른 순서면 첫 줄이 새 그룹이 아니다. 처음 순서로 되돌린 뒤 간다.
				if (!inOrder) {
					natural();
					keepWork(drawGroups);
				}
				$("#alert-groups-list li.new").first().attr("tabindex", -1).trigger("focus");
			})));
		// 한 번 보인 도구는 이 Alert를 보는 동안 둔다. 찾는 값을 지웠다고 입력란이 사라지면 focus와 이어 치던 글자를 잃는다.
		view.tools = view.tools || groups.length > GROUPS_SHOWN || !!view.find;
		$("#alert-groups-tools").prop("hidden", !view.tools);
		const said = view.find ? format.count(groups.length) + "개 중 " + format.count(list.length) + "개" : "";
		if ($("#alert-groups-count").text() !== said) $("#alert-groups-count").text(said);

		const confirm = function () { return button("새 그룹 확인").attr("id", "alert-confirm").prop("disabled", sending.has("status" + alert.id)).on("click", function () { setStatus(alert, "investigating", true); }); };
		const items = shown.map(function ({ group, isNew }) { return groupItem(group, isNew).attr("data-key", group.group_key); });
		// 새 그룹을 다 지나야 버튼에 닿는다.
		if (inOrder && added) {
			items.splice(Math.min(added, items.length), 0, $("<li>").addClass("groups-mark").append(
				$("<span>").text("여기까지 새 그룹 " + format.count(added) + "개 "), confirmable ? [confirm(),
					$("<small>").text("누르면 모든 사람의 화면에서 새 그룹 표시가 사라집니다. 상태는 바뀌지 않습니다.")] : null));
		}
		const $groups = $("<ul>").addClass("groups plain-list").append(items);
		if (items.length) $groups.children().first().attr("tabindex", -1); // "아래 목록으로"가 오는 곳
		// 10줄을 넘으면 스크롤 상자다(모두 보기, 새 그룹이 많을 때, 찾은 결과). 키보드로 닿아야 화살표로 넘길 수 있다.
		// 상자가 없으면 새 그룹 1,000개에서 상세가 수만 px이 된다.
		if (shown.length > GROUPS_SHOWN) $groups.addClass("groups-all").attr({ tabindex: 0, "aria-label": "그룹 목록" });
		$("#alert-groups-list").empty().append($groups,
			!list.length ? $("<p>").addClass("note").text("맞는 그룹이 없습니다.") : null,
			total === 1 ? $("<p>").addClass("note").text("억제 시간 동안 새로 걸린 그룹이 여기에 더해집니다.") : null);

		$groups[0].scrollTop = top;

		const toggle = function (all, text) {
			return button(text).attr("id", "alert-groups-toggle").on("click", function () {
				view.all = all;
				keepWork(drawGroups);
				$("#alert-groups-toggle").trigger("focus");
			});
		};
		$("#alert-groups-foot").empty().append(
			list.length > limit ? $("<p>").addClass("note").append(view.all ? toggle(false, "줄여 보기") : [
				(inOrder ? format.count(total) + "개 중 최근에 더해진 " : format.count(list.length) + "개 중 ") + format.count(shown.length) + "개 · ",
				toggle(true, "모두 보기 (" + format.count(list.length) + "개)")]) : null,
			confirmable && !inOrder ? $("<p>").addClass("note").append("새 그룹 확인은 \"최근에 더해진 순\"으로 모두 보일 때 할 수 있습니다. ",
				button("최근에 더해진 순으로 보기").on("click", function () {
					natural();
					keepWork(drawGroups);
					$("#alert-confirm").trigger("focus");
				})) : null);
		if (inside && !active.isConnected) refocus(at, was); // 있던 것이 지워졌다.
	}

	// drawGroups가 다시 만든 것 가운데 focus가 있던 것과 같은 것을 찾아 돌려준다. 없으면 그룹 제목이다(body로 가면 Esc가 듣지 않는다).
	function refocus(at, was) {
		const $same = at === undefined ? $() : $("#alert-groups-list li").filter(function () { return this.dataset.key === at; });
		const to = was.link && $same.find("a")[0] || $same.attr("tabindex", -1)[0] || was.id && document.getElementById(was.id) ||
			was.box && $("#alert-groups-list ul[tabindex=0]")[0] || was.go && $("#alert-groups-new button")[0] || $("#alert-groups-title")[0];
		to.focus({ preventScroll: true });
	}

	// 그룹 한 건은 두 줄이다. 값을 누르면 규칙의 검색식과 그 값으로, 그 그룹의 처음 ~ 마지막 시각을 찾는다.
	// 규칙을 아직 읽지 못했거나 Alert를 만든 뒤 규칙이 바뀌었으면 그 값만으로 찾는다.
	function groupItem(group, isNew) {
		const { alert, rule } = rolled || {};
		const key = group.group_key;
		const same = rule && alert && Date.parse(rule.updated_at) < Date.parse(alert.created_at);
		const full = same ? format.groupQuery(rule.query, key) : null;
		const to = Date.parse(group.last_seen) + 1; // 끝은 포함하지 않는다.
		const [first, last, at] = [group.first_seen, group.last_seen, group.added_at].map(function (time) { return format.time(time).slice(0, 19); });
		const day = function (text, than) { return text.slice(0, 10) === than.slice(0, 10) ? text.slice(11) : text; }; // 날짜는 한 번만 적는다.
		return $("<li>").toggleClass("new", isNew).append(
			$("<div>").addClass("group-top").append(
				// 값이 길어 해시로 저장된 그룹은 검색 조건이 아니다.
				format.hashedGroup(key) ? [$("<span>").addClass("mono").text(key), $("<small>").text("(값이 길어 줄여 저장됨. 검색으로 바로 찾을 수 없음)")] :
					searchLink(format.clip(key), full === null ? key : full, Math.max(Date.parse(group.first_seen), to - MAX_SEARCH), to).addClass("mono"),
				isNew ? $("<b>").addClass("group-new").text("새로") : null,
				$("<span>").addClass("number").text((group.distinct_count ? "서로 다른 " + (rule && rule.distinct_field || "값") + " " + format.count(group.distinct_count) + "개 · " : "") +
					"이벤트 " + format.count(group.event_count) + "건")),
			$("<div>").addClass("group-times").attr("title", format.range(group.first_seen, group.last_seen) + " · " + format.time(group.added_at) + "에 더해짐")
				.text(first + " ~ " + day(last, first) + " · " + day(at, last) + "에 더해짐"));
	}

	// ---- 근거 ----

	function searchLink(text, query, from, to) {
		return $("<a>").attr("href", format.link("search", { q: query, from: new Date(from).toISOString(), to: new Date(to).toISOString() })).text(text);
	}

	function evidence(alert) {
		const { events, missing_event_ids: missing, error } = alert.evidence;
		const end = Date.parse(alert.last_seen) + 1;
		if (error) { // 0건이 아니라 모르는 것이다.
			return $("<div>").append(
				format.errorBox({ title: "근거 이벤트를 읽지 못함", message: error.message }, function () { openDetail(alert.id); }),
				$("<p>").addClass("note").text("아래 id를 누르면 이벤트를 하나씩 검색합니다."),
				$("<ul>").append(alert.evidence_event_ids.map(function (id) {
					return $("<li>").append(searchLink(id, "id=" + id, end - EVIDENCE_SPAN, end));
				})));
		}
		const list = function (events) { return $("<ul>").addClass("evidence plain-list").append(events.map(evidenceItem)); };
		const rest = events.slice(EVIDENCE_SHOWN);
		return $("<div>").append(
			!events.length && !missing.length ? $("<p>").addClass("note").text("이 Alert에는 근거 이벤트가 없습니다.") : null,
			events.length ? $("<p>").addClass("note").text((alert.group_count ?
				"이 Alert가 마지막으로 바뀐 평가의 이벤트를 그룹마다 돌아가며 " + format.count(events.length) + "건 골랐습니다. 그룹이 100개를 넘거나 오래 이어지면 이벤트가 없는 그룹이 있습니다. 그때는 그룹의 값을 눌러 찾으세요." :
				"최근 " + format.count(events.length) + "건입니다.") + " 줄을 누르면 여기서 펼칩니다. 심각도는 이벤트의 것이라 Alert의 심각도와 다를 수 있습니다.") : null,
			missing.length ? $("<p>").addClass("note").text("근거 " + format.count(missing.length) + "건은 보관 기간(30일)이 지나 볼 수 없습니다.") : null,
			list(events.slice(0, EVIDENCE_SHOWN)),
			// 접은 것은 기억하지 않는다. 다시 그리면 접힌다. 안에 펼쳐 둔 근거가 있을 때만 열어 그것이 보이게 한다.
			rest.length ? $("<details>").addClass("evidence-more").prop("open", rest.some(function (event) { return opened.has(event.id); })).append($("<summary>").text("나머지 " + format.count(rest.length) + "건 보기"), list(rest)) : null);
	}

	// 근거 한 건. 줄을 누르면 그 자리에서 펼친다. 필드는 상세 응답에 다 있어 요청하지 않고, 원본만 눌렀을 때 읽는다.
	// summary 안에는 링크를 두지 않는다.
	function evidenceItem(event) {
		const at = Date.parse(event.timestamp);
		const facts = [event.source_type, event.host, event.username, event.src_ip, event.action].filter(Boolean);
		const from = format.time(at - AROUND).slice(5, 19), to = format.time(at + AROUND).slice(5, 19);
		const values = ["src_ip", "username", "host"].map(function (name) { return event[name] ? format.condition(name, event[name]) : null; }).filter(Boolean);
		return $("<li>").append($("<details>").prop("open", opened.has(event.id)).append(
			$("<summary>").append(
				$("<span>").addClass("mono").text(format.time(event.timestamp)),
				format.severity(event.severity),
				$("<span>").addClass("evidence-facts").text(format.clip(facts.join(" · "))),
				$("<span>").addClass("evidence-message").text(format.clip(event.message))),
			$("<dl>").append(EVIDENCE_FIELDS.filter(function (name) { return event[name]; }).flatMap(function (name) { return fact(name, $("<span>").text(event[name])); })),
			$("<p>").addClass("evidence-full").text(event.message),
			// 자정을 넘으면 양쪽에 날짜를 적는다.
			$("<p>").append(searchLink("앞뒤 5분의 모든 이벤트", "", at - AROUND, at + AROUND), " 조건 없음 · " + from + " ~ " + (from.slice(0, 5) === to.slice(0, 5) ? to.slice(6) : to)),
			values.length ? $("<p>").addClass("evidence-values").append("이 값만 · 앞뒤 30분", values.map(function (query) { return searchLink(query, query, at - NEARBY, at + NEARBY); })) : null,
			$("<div>").addClass("evidence-open").append(rawPart(event), searchLink("Search에서 이 이벤트만 열기", "id=" + event.id, at, at + 1))
		).on("toggle", function () { opened[this.open ? "add" : "delete"](event.id); })); // toggle은 위로 퍼지지 않아 줄마다 건다.
	}

	function rawPart(event) {
		const state = raws.get(event.id), $box = $("<div>").addClass("evidence-raw").attr({ "data-id": event.id, tabindex: -1 });
		if (!state) return $box.append(button("원본 JSON 보기").on("click", function () { readRaw(event); }));
		if (state.loading) return $box.append($("<p>").attr("role", "status").text("원본을 불러오는 중…"));
		if (state.error) return $box.append(format.errorBox({ ...state.error, title: "원본을 읽지 못함" }, function () { readRaw(event); }));
		return $box.append($("<pre>").attr({ tabindex: 0, "aria-label": "원본 JSON" }).text(state.text));
	}

	function readRaw(event) {
		const { signal } = rawing;
		const show = function (state) {
			if (signal.aborted) return;
			raws.set(event.id, state);
			// 상세를 다시 읽어 본문을 새로 그렸을 수 있다. 지금 있는 자리를 찾는다.
			const $old = $body.find(".evidence-raw").filter(function () { return this.dataset.id === event.id; });
			const focused = $old.is(function () { return this.contains(document.activeElement); }), $new = rawPart(event);
			// 담당자나 메모를 쓰는 중이면 위에서 늘어난 만큼 입력란이 밀리지 않게 한다(상세가 맨 위에 있어도). 아니면 누른 자리가 그대로 있는 것이 맞다.
			const typing = $(document.activeElement).closest("#alert-assignee-form, #alert-note-form").length;
			if (typing) keepWork(function () { $old.replaceWith($new); }, true);
			else $old.replaceWith($new);
			if (focused) ($new.find("pre, button")[0] || $new[0]).focus({ preventScroll: true });
		};
		show({ loading: true });
		api.eventText(event.id, event.timestamp, signal).then(function (text) {
			show({ text: format.prettyJSON(Object.fromEntries(format.jsonMembers(text)).raw) });
		}, function (error) { show({ error: error }); });
	}

	// ---- 관련 이벤트 ----

	function readRule(alert, $rule, $related) {
		const { signal } = reading;
		$related.empty().append($("<p>").addClass("note").text("규칙을 확인하는 중…"));
		const show = function (rule) {
			keepWork(function () {
				$rule.append(rule ? $("<a>").attr("href", format.link("rules", { id: rule.id })).text("규칙 보기") : $("<small>").text("지워진 규칙"),
					$("<a>").attr("href", format.link("alerts", { rule_id: alert.rule_id })).text("이 규칙의 Alert"));
				// 규칙보다 먼저 닫기가 거절됐으면 기간이 늘어 있다. 지금 아는 값으로 그린다.
				$related.empty().append(related(rolled && rolled.alert.id === alert.id ? rolled.alert : alert, rule));
				// 그룹의 링크에 규칙의 검색식을, 서로 다른 값의 수에 그 필드의 이름을 붙인다.
				if (rolled && rolled.alert.id === alert.id) {
					rolled.rule = rule;
					drawGroups();
					redrawGrownBox();
				}
			});
		};
		api.request("GET", "/rules/" + alert.rule_id, { signal: signal }).then(function (rule) {
			if (!signal.aborted) show(rule);
		}, function (error) {
			if (signal.aborted) return;
			if (error.status === 404) return show(null);
			keepWork(function () {
				$related.empty().append(format.errorBox({ ...error, title: "규칙을 읽지 못함" }, function () {
					$("#alert-close").trigger("focus");
					readRule(alert, $rule, $related);
				}));
			});
		});
	}

	// Alert에는 탐지할 때의 검색식이 없다. 그 뒤로 고치지 않은 규칙이면 지금의 검색식과 같다.
	// 고쳤거나 지워졌으면 그룹 조건만 쓴다. 근거는 언제나 자신의 그룹에 있으므로 빠지지 않는다.
	function related(alert, rule) {
		const key = alert.group_key;
		const same = rule && Date.parse(rule.updated_at) < Date.parse(alert.created_at);
		const why = !rule ? "규칙이 지워져" : "Alert를 만든 뒤 규칙이 바뀌어";
		// 묶음 Alert의 group_key는 group_by의 이름("src_ip")이라 검색 조건이 아니다. 더하면 틀린 검색이 된다. 규칙의 검색식만 쓴다.
		if (alert.group_count) {
			if (!same) return $("<p>").text(why + " 탐지할 때의 검색식을 알 수 없습니다. 위의 그룹에서 값을 눌러 그룹마다 찾으세요.");
			// first_seen은 처음 값 그대로라 근거가 더 이를 수 있다(보통 Alert와 같은 기준).
			const end = Date.parse(alert.last_seen) + 1, early = (alert.evidence.events || []).map(function (event) { return Date.parse(event.timestamp); });
			return [$("<p>").append(searchLink(rule.query || "(조건 없음)", rule.query, Math.max(Math.min(Date.parse(alert.first_seen), ...early), end - MAX_SEARCH), end), " · 모든 그룹"),
				$("<p>").addClass("note").text("규칙의 검색식만으로 찾습니다. 그룹 하나만 보려면 위의 그룹에서 값을 누르세요.")];
		}
		if (format.hashedGroup(key)) {
			return $("<p>").text("그룹의 값이 너무 길거나 검색할 수 없는 문자가 있어 해시로 저장됐습니다. 이 값으로는 검색할 수 없으니 아래 근거 이벤트를 하나씩 여세요.");
		}
		if (!same && key === "") {
			return $("<p>").text(why + " 탐지할 때의 검색식을 알 수 없고 그룹도 없어 검색을 만들 수 없습니다. 아래 근거 이벤트를 하나씩 여세요.");
		}
		const full = same ? format.groupQuery(rule.query, key) : null;
		const query = full === null ? key : full;
		const note = full !== null ? "규칙의 검색식" + (key && "과 그룹") + "으로 찾습니다. 탐지한 뒤에 들어온 이벤트도 나올 수 있습니다." :
			(same ? "검색식이 너무 길어" : why) + " 그룹만으로 찾습니다. 탐지와 관계없는 이벤트도 나옵니다.";

		// first_seen은 처음 값 그대로라 근거가 더 이를 수 있다. 근거를 읽지 못했으면 있을 수 있는 구간을 모두 넣는다.
		const to = Date.parse(alert.last_seen) + 1; // 끝은 포함하지 않는다.
		const { events } = alert.evidence;
		const times = events ? events.map(function (event) { return Date.parse(event.timestamp); }) : [to - EVIDENCE_SPAN];
		const from = Math.max(Math.min(Date.parse(alert.first_seen), ...times), to - MAX_SEARCH);
		return [$("<p>").append(searchLink(query, query, from, to)), $("<p>").addClass("note").text(note)];
	}

	MiniSIEM.views.alerts = { open: open, update: update, close: close };
})();
