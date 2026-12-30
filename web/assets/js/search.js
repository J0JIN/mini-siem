// Search 화면. 검색식(q)과 기간(range 또는 from, to)은 주소에, 열과 페이지 크기는 브라우저에, 이름을 붙인 검색은 서버에 저장한다.
(function () {
	const { api, format } = MiniSIEM;

	const HOUR = 3600 * 1000;
	// 서버의 저장된 검색도 이 이름을 쓴다. 바꾸면 internal/metastore의 searchRanges와 DB의 제약도 바꾼다.
	const RANGES = { "15m": HOUR / 4, "1h": HOUR, "4h": 4 * HOUR, "24h": 24 * HOUR, "7d": 7 * 24 * HOUR, "30d": 30 * 24 * HOUR };
	const DEFAULT_RANGE = "1h";
	const PAGE_SIZES = [50, 100, 200, 500, 1000];

	const COLUMNS = ["severity", "source_type", "source", "host", "category", "action", "src_ip", "dst_ip", "username",
		"process_name", "event_code", "tags", "message", "ingested_at", "id"];
	const DEFAULT_COLUMNS = ["severity", "source_type", "host", "action", "src_ip", "username", "message"];
	const DETAIL_FIELDS = ["timestamp", "ingested_at", "id", "tenant_id", "source_type", "source", "host", "severity", "category",
		"action", "message", "src_ip", "dst_ip", "username", "process_name", "event_code", "tags"];
	// 상세의 맨 위에 모으는 값. 누가, 어디, 결과의 세 묶음이고 값이 있는 것만 보인다. 복사 버튼은 이 여섯과 message에만 있다.
	const KEY_FIELDS = [["src_ip", "username"], ["host", "dst_ip"], ["action", "category"]];
	const REST_FIELDS = ["source_type", "source", "process_name", "event_code", "tags", "id", "tenant_id", "timestamp", "ingested_at"];
	const RELATED_FIELDS = ["src_ip", "dst_ip", "username", "host", "process_name"];
	const RELATED_SPAN = HOUR / 2;
	const AROUND_SPAN = 5 * 60 * 1000;
	const MAX_ATTRIBUTES = 500; // 이벤트 하나에 수만 개가 있을 수 있다. 나머지는 원본 JSON에서 본다.

	// 내보내기는 받은 부분을 브라우저에 모두 두었다가 파일 하나로 만든다. 건수는 한 번에 1,000건씩 50번이고,
	// 크기는 메모리가 적은 기기의 탭도 견디면서 응답 하나(items 40MiB)가 CSV로 늘어도 들어가는 값이다.
	const EXPORT_ROWS = 50000;
	const EXPORT_MIB = 100;
	const EXPORT_PAGE = 1000; // 서버가 받는 가장 큰 page_size
	// page_size를 줄이면 나을 수 있는 오류. timeout은 브라우저가 기다리다 끊은 것이다.
	const EXPORT_LARGE = ["result_too_large", "search_memory_limit"];
	const EXPORT_SLOW = ["search_timeout", "timeout"];
	const EXPORT_BUSY = 30;   // 429를 이만큼 이어서 받으면 멈추고 알린다.

	const PREFS_KEY = "minisiem.search";

	// 고정된 틀이다. 값은 넣지 않고, 아래에서 모두 텍스트로 채운다.
	const TEMPLATE = `
		<form id="search-form" class="filters" novalidate>
			<label class="search-query">검색식
				<textarea id="search-q" rows="1" spellcheck="false" autocapitalize="off" aria-describedby="search-error"
					placeholder='source_type=auth severity>=3 "failed password"'></textarea>
			</label>
			<label>기간
				<select id="search-range">
					<option value="15m">최근 15분</option>
					<option value="1h">최근 1시간</option>
					<option value="4h">최근 4시간</option>
					<option value="24h">최근 24시간</option>
					<option value="7d">최근 7일</option>
					<option value="30d">최근 30일</option>
					<option value="custom">직접 지정</option>
				</select>
			</label>
			<label class="search-custom">시작 <input id="search-from" type="datetime-local" step="1"></label>
			<label class="search-custom">끝 <input id="search-to" type="datetime-local" step="1"></label>
			<button type="submit" class="primary">검색</button>
		</form>
		<details id="search-help">
			<summary>검색 문법</summary>
			<ul>
				<li><code>source_type=auth severity>=3 "failed password"</code> 조건은 공백으로 잇고, 모두 맞는 이벤트를 찾습니다.</li>
				<li><code>(action=failure OR action=blocked) NOT host=web01</code> 하나라도 맞으면 <code>OR</code>, 아닌 것은 <code>NOT</code>입니다. 괄호가 없으면 공백이 <code>OR</code>보다 먼저 묶입니다. 소문자도 같으므로 문구는 <code>"file not found"</code>처럼 감쌉니다.</li>
				<li><code>action!=failure</code> 값이 없는 이벤트도 나옵니다. <code>host=""</code>는 값이 없는 이벤트입니다.</li>
				<li><code>&gt; &gt;= &lt; &lt;=</code>는 severity와 시각에만 씁니다.</li>
				<li>공백이나 기호가 든 값은 큰따옴표로 감싸고, 안의 <code>"</code>와 <code>\\</code>는 <code>\\"</code>, <code>\\\\</code>로 씁니다.</li>
				<li>메시지는 단어 단위로 찾습니다. 한국어는 띄어쓰기 단위라 <code>로그인</code>으로 <code>로그인이</code>를 찾지 못합니다.</li>
				<li><code>attributes.dst_port=443</code> 정규화되지 않은 필드는 경로로 찾습니다.</li>
				<li><code>| stats count by src_ip</code>, <code>| sort severity desc</code>, <code>| limit 50</code>은 조건 뒤에 씁니다.</li>
				<li><code>| stats dc(src_ip) by username</code> 이벤트 수 대신 서로 다른 값의 수를 셉니다. <code>| sort dc desc</code>로 정렬합니다.</li>
				<li>기간의 시작은 포함하고 끝은 포함하지 않습니다. 최대 30일입니다.</li>
			</ul>
		</details>
		<details id="search-saved">
			<summary>저장된 검색</summary>
			<form id="saved-form" class="filters">
				<label>이름 <input id="saved-name" type="text" required autocomplete="off" aria-describedby="saved-note"></label>
				<button type="submit">모두가 보는 목록에 저장</button>
			</form>
			<p id="saved-note" class="note">위의 검색식과 기간을 저장합니다. "최근 1시간" 같은 기간은 열 때의 시각에서 다시 셉니다. 이 서버를 쓰는 모두가 같은 목록을 보고 지울 수 있습니다.</p>
			<div id="saved-error" role="alert"></div>
			<p id="saved-status" class="notice" role="status" tabindex="-1"></p>
			<ul id="saved-list" class="plain-list" aria-label="저장된 검색"></ul>
		</details>
		<div id="search-error" role="alert"></div>
		<div class="search-bar">
			<p id="search-status" role="status" tabindex="-1"></p>
			<details id="search-columns"><summary>열 선택</summary><div></div></details>
			<div id="search-pager" class="pager"></div>
			<label>페이지 크기 <select id="search-size"></select></label>
			<div class="export" role="group" aria-label="검색 결과 내보내기">
				<button type="button" id="export-csv" disabled>CSV 받기</button>
				<button type="button" id="export-json" disabled>JSON 받기</button>
				<button type="button" id="export-cancel" hidden>받기 취소</button>
				<span id="export-progress"></span>
			</div>
		</div>
		<div id="export-result" role="status" tabindex="-1"></div>
		<div id="search-results"></div>
		<dialog id="event-drawer" class="side" aria-labelledby="event-title">
			<div class="drawer">
				<header><h2 id="event-title">이벤트 상세</h2><span id="event-position" role="status"></span><button type="button" id="event-prev" aria-label="앞 이벤트"></button><button type="button" id="event-next" aria-label="다음 이벤트"></button><button type="button" id="event-close">상세 닫기</button></header>
				<div id="event-body"></div>
			</div>
		</dialog>
		<dialog id="saved-delete-dialog" aria-labelledby="saved-delete-title">
			<h2 id="saved-delete-title">저장된 검색을 삭제할까요?</h2>
			<p id="saved-delete-name"></p>
			<p>다른 사람의 목록에서도 사라지며 되돌릴 수 없습니다.</p>
			<div id="saved-delete-error" role="alert"></div>
			<div class="actions"><button type="button" id="saved-delete-cancel" autofocus>취소</button><button type="button" id="saved-delete-confirm" class="danger">삭제</button></div>
		</dialog>`;

	let $results, $status, $error, $drawer, $saved, $savedStatus, $savedError, $savedDialog, $pager;
	let base;        // 화면에 있는 결과를 만든 조건. { query, range, from, to }는 그때 폼에 있던 값이다. 결과가 없으면 null이다.
	let unapplied;   // 폼이 base와 다르면 알리는 표시(format.unapplied)
	let topFocus;    // 위쪽 페이지 이동에서 방금 누른 버튼의 글. 결과가 오면 그 버튼에 focus를 둔다.
	let fitting;     // 표가 자리에 다 들어오는지 보는 ResizeObserver
	let applying;    // 폼에서 검색을 눌렀다. 결과가 올 때까지 적용하지 않은 조건의 표시를 둔다.
	let prefs;
	let search;      // 지금 주소의 검색. { params, query, from, to }
	let shown;       // 폼에 넣은 값. 사용자가 고쳤는지 비교한다.
	let cursors;     // 페이지마다의 커서. 이벤트는 현재 페이지만 둔다.
	let current;     // 화면에 있는 페이지. { page, data }. 응답을 기다리는 동안은 null이다.
	let searching, reading; // 진행 중인 검색과 상세 조회의 AbortController
	let exporting;   // 진행 중인 내보내기의 AbortController. 없으면 null이다.
	let listing;     // 저장된 검색의 목록을 읽는 요청의 AbortController
	let doomed;      // 삭제할지 묻고 있는 저장된 검색
	let refocus;     // 다시 그리면서 사라질 요소에 focus가 있었다.
	let facetsOpen;  // 사용자가 분포를 접거나 편 것. 누르기 전에는 null이고 폭에 따라 정한다.
	let opened;      // 상세에 연 이벤트. 닫혀 있으면 null이다.
	let side;        // 결과 옆에 두는 상세(format.side)

	function loadPrefs() {
		let saved = null;
		try { saved = JSON.parse(localStorage.getItem(PREFS_KEY)); } catch { /* 저장소를 쓸 수 없거나 값이 깨졌다. */ }
		saved = saved || {};
		return {
			columns: Array.isArray(saved.columns) ? saved.columns.filter(function (c) { return COLUMNS.includes(c); }) : DEFAULT_COLUMNS,
			size: PAGE_SIZES.includes(saved.size) ? saved.size : 100,
		};
	}

	function savePrefs() {
		try { localStorage.setItem(PREFS_KEY, JSON.stringify(prefs)); } catch { /* 이번 화면에서만 유지된다. */ }
	}

	function button(text) { return $("<button>").attr("type", "button").text(text); }

	// ---- 화면 ----

	function open($root) {
		$root.html(TEMPLATE);
		$results = $("#search-results");
		$status = $("#search-status");
		$error = $("#search-error");
		$drawer = $("#event-drawer");
		$saved = $("#search-saved");
		$savedStatus = $("#saved-status");
		$savedError = $("#saved-error");
		$savedDialog = $("#saved-delete-dialog");
		$pager = $("#search-pager");
		prefs = loadPrefs();
		search = current = exporting = facetsOpen = opened = base = topFocus = null;
		unapplied = format.unapplied($("#search-form"), function () {
			if (!base) return null;
			const range = $("#search-range").val(), custom = range === "custom";
			// 앞뒤 공백만 다른 검색식은 바뀐 것이 아니다. 시작과 끝은 직접 지정일 때만 조건이다.
			const differs = { "search-q": $("#search-q")[0].value.trim() !== base.query.trim(), "search-range": range !== base.range,
				"search-from": custom && $("#search-from").val() !== base.from, "search-to": custom && $("#search-to").val() !== base.to };
			// 기간만 바꿔도 알 수 있게 앞의 기간도 적는다.
			return { ids: Object.keys(differs).filter(function (id) { return differs[id]; }),
				before: (base.text.trim() || "조건 없음") + " · 기간 " + (base.range === "custom" ? (base.from + " ~ " + base.to).replaceAll("T", " ") :
					$("#search-range").children().filter(function () { return this.value === base.range; }).text()) };
		});
		$status.after(unapplied.$stale);
		refocus = applying = false;
		// 표가 넘쳐 가로로 스크롤되면 열 이름을 문서에 붙일 수 없다(스크롤 상자 안의 sticky는 그 상자에 붙는다). 다 들어올 때만 CSS가 붙인다.
		// 바깥 상자만 보면 긴 값이 들어와 표만 넓어질 때를 놓친다. 표도 함께 본다. 열 선택, 옆 상세, 창 폭이 모두 둘 중 하나의 크기를 바꾼다.
		const narrow = matchMedia("(max-width: 720px)");
		fitting = new ResizeObserver(function () {
			const wrap = $("#search-table")[0];
			if (wrap) wrap.classList.toggle("fits", !narrow.matches && wrap.firstChild.scrollWidth <= wrap.clientWidth);
		});
		// click은 open이 바뀌기 전에 온다.
		$results.on("click", "#search-facets > summary", function () { facetsOpen = !this.parentNode.open; });

		$("#search-form").on("submit", function (event) { event.preventDefault(); submit(); });
		$("#search-q").on("keydown", function (event) {
			// 한글을 조합하는 중의 Enter는 글자를 확정할 뿐이다.
			if (event.key !== "Enter" || event.shiftKey || event.originalEvent.isComposing) return;
			event.preventDefault();
			submit();
		});
		$("#search-range").on("change", showCustom);

		for (const name of COLUMNS) {
			const $box = $("<input>").attr("type", "checkbox").val(name).prop("checked", prefs.columns.includes(name));
			$("#search-columns div").append($("<label>").append($box, document.createTextNode(name)));
		}
		$("#search-columns").on("change", "input", function () {
			prefs.columns = $("#search-columns input:checked").map(function () { return this.value; }).get();
			savePrefs();
			if (current) $("#search-table").replaceWith(table(current.data));
			if (opened) mark(); // 새로 그린 줄에 연 줄의 표시를 다시 붙인다.
			$("#search-narrow-note").empty().append(narrowNote());
		});
		for (const size of PAGE_SIZES) $("#search-size").append($("<option>").val(size).text(format.count(size) + "건"));
		$("#search-size").val(prefs.size).on("change", function () {
			prefs.size = Number(this.value);
			savePrefs();
			cursors = [undefined];
			run(0);
		});

		$("#export-csv").on("click", function () { startExport("csv"); });
		$("#export-json").on("click", function () { startExport("json"); });
		$("#export-cancel").on("click", function () { stopExport("받기를 취소했습니다. 파일을 만들지 않았습니다."); });

		// 펼칠 때마다 읽는다. 다른 브라우저에서 저장한 것이 보이고, 쓰지 않으면 요청도 없다.
		$saved.on("toggle", function () {
			if (!this.open) return;
			$savedError.children(".unread").remove(); // 접은 동안 실패한 저장과 삭제의 안내는 남긴다.
			readSaved();
		});
		$("#saved-form").on("submit", function (event) { event.preventDefault(); saveSearch($(this)); });
		$("#saved-delete-cancel").on("click", function () { $savedDialog[0].close(); });
		$("#saved-delete-confirm").on("click", removeSaved);

		$("#event-close").on("click", closeDrawer);
		$("#event-prev, #event-next").on("click", function () {
			const items = current.data.items;
			openEvent(items[items.indexOf(opened) + (this.id === "event-prev" ? -1 : 1)], this);
		});
		$drawer.on("click", function (event) { if (event.target === this && this.matches(":modal")) closeDrawer(); }) // 모달의 바깥을 누름
			.on("cancel", function (event) { event.preventDefault(); closeDrawer(); }) // 모달의 Esc
			.on("close", function () { if (!this.open) closeDrawer(); }); // 이 이벤트는 늦게 온다. 그사이 다시 열었을 수 있다.
		side = format.side($drawer[0], { list: $results, near: "#event-drawer, #search-table", close: closeDrawer, closer: $("#event-close")[0], keep: keepPlace,
			anchor: function () { return $("#event-body > dl")[0]; } });
	}

	function close() {
		side.stop();
		fitting.disconnect();
		searching.abort();
		if (exporting) exporting.abort();
		if (listing) listing.abort();
		closeDialogs();
	}

	function closeDialogs() {
		closeDrawer();
		if ($savedDialog[0].open) $savedDialog[0].close();
	}

	function closeDrawer() {
		// close 이벤트를 기다리지 않는다. 화면을 떠나면 그 전에 DOM이 없어진다.
		if (reading) reading.abort();
		const dialog = $drawer[0], $time = openedRow().find(".time");
		const near = dialog.contains(document.activeElement) || $(document.activeElement).closest("#search-table").length;
		keepPlace(function () { if (dialog.open) dialog.close(); });
		opened = null;
		$results.find("[aria-current]").removeAttr("aria-current");
		$("#event-body").empty(); // 다른 사용자가 이어 쓸 수 있다. 닫힌 상세에 앞의 이벤트를 남기지 않는다.
		if (near) $time.trigger("focus"); // ∧∨로 옮겼으면 처음 누른 줄이 아니라 보던 줄이다.
	}

	function openedRow() {
		const items = current ? current.data.items : [];
		return $results.find("tr.event").filter(function (i) { return items[i] === opened; });
	}

	// 옆 상세가 열리거나 닫히면 표의 열이 바뀌어 두 줄이던 줄이 한 줄이 되고 아래 줄이 움직인다.
	// 보던 줄이 화면의 같은 자리에 있게 그만큼 스크롤한다. 스크롤할 수 있는 범위 안에서만 맞는다.
	function keepPlace(change) {
		const row = openedRow()[0], top = row && row.getBoundingClientRect().top;
		change();
		if (row) scrollBy({ top: row.getBoundingClientRect().top - top, behavior: "instant" });
	}

	// 연 줄의 표시와 상세 머리의 위치, 앞뒤 버튼을 맞춘다.
	function mark() {
		const items = current.data.items, at = items.indexOf(opened);
		$results.find("[aria-current]").removeAttr("aria-current");
		openedRow().find(".time").attr("aria-current", "true");
		$("#event-position").text((at + 1) + " / " + items.length);
		$("#event-prev").prop("disabled", at === 0);
		$("#event-next").prop("disabled", at === items.length - 1);
	}

	function showCustom() { $(".search-custom").toggle($("#search-range").val() === "custom"); }

	function update(params) {
		closeDialogs();
		$("#export-result").empty();
		if (exporting) stopExport("검색이 바뀌어 받기를 취소했습니다. 파일을 만들지 않았습니다.");
		const query = params.get("q") || "";
		let from = params.get("from"), to = params.get("to"), range = "custom";
		if (from === null || to === null) {
			range = Object.hasOwn(RANGES, params.get("range")) ? params.get("range") : DEFAULT_RANGE;
			// 끝은 포함하지 않으므로 올림해야 방금 들어온 이벤트가 빠지지 않는다.
			const end = Math.ceil(Date.now() / 1000) * 1000;
			from = new Date(end - RANGES[range]).toISOString();
			to = new Date(end).toISOString();
		}
		// picked는 막대에서 골라 온 주소다. 그 표시는 history의 이 항목에만 있어, 새 탭이나 손으로 연 같은 주소에는 없다.
		search = { params: range === "custom" ? { from: from, to: to } : { range: range }, query: query, from: from, to: to,
			picked: !!(history.state && history.state.picked) };

		$("#search-q").val(query);
		$("#search-range").val(range);
		$("#search-from").val(format.time(from).replace(" ", "T"));
		$("#search-to").val(format.time(to).replace(" ", "T"));
		showCustom();
		// textarea와 날짜 입력은 줄바꿈이나 형식을 바꿔 돌려주므로, 넣은 값이 아니라 돌려받은 값을 기억한다.
		shown = { query: $("#search-q")[0].value, from: $("#search-from").val(), to: $("#search-to").val() };
		search.form = { ...shown, range: range, text: query };
		// 폼에서 검색을 눌렀으면 결과가 올 때까지 표시를 그대로 둔다. 화면에 있는 것은 아직 앞의 결과다.
		// 주소로 조건이 바뀐 것이면(뒤로 가기, 막대, 값 누르기) 폼이 주소의 값이므로 지운다.
		if (!applying) base = null;
		applying = false;
		unapplied.draw();
		MiniSIEM.showRange(from, to);

		cursors = [undefined];
		run(0);
	}

	// 폼에 입력한 검색을 주소의 조건으로 바꾼다. 기간을 읽을 수 없으면 알리고 null을 돌려준다.
	function typedParams() {
		const typed = $("#search-q")[0].value;
		const params = { q: typed === shown.query ? search.query : typed };
		const range = $("#search-range").val();
		if (range !== "custom") {
			params.range = range;
		} else {
			for (const name of ["from", "to"]) {
				const value = $("#search-" + name).val();
				const at = new Date(value);
				if (isNaN(at)) {
					showError({ title: "기간을 읽을 수 없음", message: "시작과 끝의 날짜와 시각을 모두 입력하세요. 연도는 네 자리입니다." });
					$("#search-" + name).trigger("focus");
					return null;
				}
				params[name] = value === shown[name] ? search[name] : at.toISOString();
			}
		}
		return params;
	}

	function submit() {
		const params = typedParams();
		if (!params) return;
		applying = true;
		MiniSIEM.go("search", params);
	}

	function searchFor(query) { MiniSIEM.go("search", { q: query, ...search.params }); }

	// 막대에서 고른 구간만 본다. 검색식은 그대로다. 첫 구간과 끝 구간은 지금 기간의 밖으로 나가지 않게 자른다. 그 밖의 이벤트는 막대가 세지 않았다.
	function narrow(from, to) {
		const iso = function (at) { return new Date(at).toISOString(); };
		// 같은 막대를 연달아 눌러도 주소가 같아 history 항목은 하나다.
		location.hash = format.link("search", { q: search.query, from: iso(Math.max(from, new Date(search.from))), to: iso(Math.min(to, new Date(search.to))) });
		// 방금 만든 history 항목에 표시한다. "이전 기간으로"는 이 표시가 있을 때만 보이므로 history.back()이 좁히기 전의 검색으로 간다.
		history.replaceState({ picked: true }, "");
	}

	// ---- 검색 ----

	function run(page) {
		// 다른 조건의 결과 옆에 앞의 이벤트가 남지 않게 닫는다. 상세 안에 있던 focus는 표로 갔다가 결과가 오면 상태 글로 간다.
		closeDrawer();
		if (searching) searching.abort();
		const { signal } = searching = new AbortController();
		current = null;
		showExport();
		// 위쪽 페이지 이동에서 넘긴 것일 때만 그 버튼으로 돌아간다. 새 검색이면 다른 focus처럼 결과 요약으로 간다.
		const top = topFocus;
		topFocus = null;
		refocus = refocus || [$results[0], $error[0], $pager[0]].some(function (el) { return el.contains(document.activeElement); });
		$pager.prop("inert", true);
		// 기다리는 동안 사용자가 옮긴 focus와 스크롤은 건드리지 않는다.
		const land = function () {
			if (!top || document.activeElement !== document.body) return;
			const same = $pager.prop("inert", false).children("button:enabled").filter(function () { return this.textContent === top; })[0];
			(same || $status[0]).focus({ preventScroll: true });
		};
		$error.empty();
		$("#search-q").removeAttr("aria-invalid");
		$status.text("검색 중…");
		$results.attr("aria-busy", "true").prop("inert", true); // 이전 결과는 흐리게 남기고 누를 수 없게 한다.

		const { form } = search;
		api.search({ query: search.query, from: search.from, to: search.to, page_size: prefs.size, cursor: cursors[page] }, signal)
			.then(function (data) {
				if (signal.aborted) return;
				current = { page: page, data: data };
				cursors[page + 1] = data.next_cursor;
				base = form;
				unapplied.draw();
				render();
				showExport();
				land();
				settle();
			}, function (error) {
				if (signal.aborted) return;
				// 앞의 결과가 화면에 없으므로 비교할 것도 없다.
				base = null;
				unapplied.draw();
				$pager.empty();
				$results.empty();
				$status.text("검색하지 못했습니다.");
				showError(error, function () { run(page); });
				land();
				settle();
			});
	}

	function settle() {
		$results.removeAttr("aria-busy").prop("inert", false);
		$pager.prop("inert", false);
		// 기다리는 동안 사용자가 다른 곳으로 옮긴 focus는 가져오지 않는다.
		if (refocus && document.activeElement === document.body) $status.trigger("focus");
		refocus = false;
	}

	function showError(error, retry) {
		// 검색식과 요청의 오류는 그대로 다시 보내도 결과가 같다.
		$error.empty().append(queryErrorBox(error, search.query, error.status === 400 ? null : retry));
	}

	// query를 보낸 요청의 오류 상자. 검색식 오류면 틀린 자리를 상자와 입력란에 표시한다.
	function queryErrorBox(error, query, retry) {
		const $box = format.errorBox(error, retry);
		if (error.code === "invalid_query") {
			const marked = format.markQuery(query, error.details.position);
			$box.children("strong").text("검색식 오류");
			$box.children("p").text(error.details.position + "번째 글자: " + error.details.reason);
			$box.children("p").after(marked.$el);
			const input = $("#search-q").attr("aria-invalid", "true")[0];
			if (input.value === query) input.setSelectionRange(marked.start, marked.end);
		}
		return $box;
	}

	// ---- 저장된 검색 ----
	// 검색과 따로 읽고 쓴다. 여기서 실패해도 검색은 그대로 된다.

	// message가 있으면 읽은 뒤에도 그 글을 남긴다.
	function readSaved(message) {
		if (listing) listing.abort();
		const { signal } = listing = new AbortController();
		$savedStatus.text(message || "불러오는 중…");
		api.request("GET", "/saved-searches", { signal: signal }).then(function ({ items }) {
			if (signal.aborted) return;
			$("#saved-list").empty().append(items.map(savedRow));
			if (!message) $savedStatus.text(items.length ? format.count(items.length) + "개" : "저장된 검색이 없습니다.");
		}, function (error) {
			if (signal.aborted) return;
			$("#saved-list").empty();
			$savedStatus.text(message || "");
			$savedError.append(format.errorBox({ ...error, title: "저장된 검색을 읽지 못함" }, function () {
				$savedError.empty();
				$savedStatus.trigger("focus"); // 누른 버튼은 사라졌다.
				readSaved();
			}).addClass("unread"));
		});
	}

	function savedRow(item) {
		const custom = item.range === "custom";
		const params = { q: item.query, ...(custom ? { from: item.from, to: item.to } : { range: item.range }) };
		const period = custom ? format.range(item.from, item.to) : $("#search-range option").filter(function () { return this.value === item.range; }).text();
		return $("<li>").append(
			$("<div>").append(
				$("<a>").attr("href", format.link("search", params)).text(item.name).on("click", function (event) {
					if (event.ctrlKey || event.metaKey || event.shiftKey) return; // 새 탭이나 창에서 연다.
					$saved.prop("open", false).children("summary").trigger("focus"); // 결과가 바로 보이게 접는다.
					if (this.hash === location.hash) MiniSIEM.go("search", params); // 주소가 같으면 링크만으로는 다시 찾지 않는다.
				}),
				$("<small>").text(period + " · " + (item.query.trim() ? format.clip(item.query) : "모든 이벤트"))),
			button("삭제").attr("aria-label", "'" + item.name + "' 삭제").on("click", function () { askDelete(item); }));
	}

	async function saveSearch($form) {
		if ($form.attr("aria-busy")) return; // 두 번 눌렀다. 버튼을 끄면 focus를 잃는다.
		const params = typedParams();
		if (!params) return;
		const { q, ...period } = params;
		const name = $("#saved-name").val();
		$form.attr("aria-busy", "true");
		$savedError.empty();
		$("#search-q").removeAttr("aria-invalid");
		$savedStatus.text("저장하는 중…");
		let saved, failed;
		try {
			saved = await api.request("POST", "/saved-searches", { body: { name: name, query: q, ...period, range: period.range || "custom" } });
		} catch (error) { failed = error; }
		$form.removeAttr("aria-busy");
		const here = $form[0].isConnected; // 화면을 떠났어도 저장은 계속된다.
		if (!failed) {
			if (!here) return;
			if ($("#saved-name").val() === name) $form[0].reset(); // 기다리는 동안 다음 이름을 입력했을 수 있다.
			readSaved("'" + saved.name + "' 검색을 저장했습니다.");
			return;
		}
		const title = "'" + name + "' 검색" + (failed.unsure ? "이 저장됐는지 알 수 없음" : "을 저장하지 못함");
		const $box = here ? queryErrorBox({ ...failed, title: title }, q) : format.errorBox({ ...failed, title: title });
		for (const { field, message } of failed.details.errors || []) $box.append($("<p>").text((field === "name" ? "이름" : field) + ": " + message));
		if (!here) return MiniSIEM.report($box);
		$savedError.append($box);
		if (failed.unsure) readSaved(); // 저장됐으면 목록에 보인다.
		else $savedStatus.empty();
	}

	function askDelete(item) {
		doomed = item;
		$("#saved-delete-name").text("'" + item.name + "'");
		$("#saved-delete-error").empty();
		$("#saved-delete-confirm").prop("disabled", false);
		$savedDialog[0].showModal();
	}

	async function removeSaved() {
		const item = doomed, dialog = $savedDialog[0];
		$("#saved-delete-error").empty();
		$("#saved-delete-cancel").trigger("focus");
		$("#saved-delete-confirm").prop("disabled", true);
		let failed;
		try {
			await api.request("DELETE", "/saved-searches/" + encodeURIComponent(item.id));
		} catch (error) {
			if (error.status !== 404) failed = error; // 404면 다른 곳에서 이미 지웠다.
		}
		const asking = dialog.open && doomed === item; // 기다리는 동안 창을 닫거나 다른 것을 골랐을 수 있다.
		if (failed) {
			const $box = format.errorBox({ ...failed, title: "'" + item.name + "' 검색" + (failed.unsure ? "이 삭제됐는지 알 수 없음" : "을 삭제하지 못함") });
			if (failed.unsure) $box.append($("<p>").text("다시 삭제하세요. 이미 지워졌으면 그대로 끝납니다."));
			if (!dialog.isConnected) return MiniSIEM.report($box);
			(asking ? $("#saved-delete-error") : $savedError.empty()).append($box);
			if (asking) $("#saved-delete-confirm").prop("disabled", false).trigger("focus");
			return;
		}
		if (!dialog.isConnected) return;
		if (asking) dialog.close();
		$savedError.empty();
		// 창을 닫으면 브라우저가 누른 삭제 버튼으로 focus를 돌려주는데, 그 줄은 곧 사라진다.
		if ($("#saved-list")[0].contains(document.activeElement)) $savedStatus.trigger("focus");
		readSaved("'" + item.name + "' 검색을 삭제했습니다.");
	}

	// ---- 결과 ----

	// 검색식의 집계. group은 묶은 필드(없으면 null), name은 응답에서 센 수의 이름, title은 표의 제목이다. 집계가 아니면 null이다.
	function readStats() {
		const match = format.splitQuery(search.query).commands
			.match(/^\|\s*stats\s+(?:count(?!\S)|dc\s*\(\s*([^\s()|]+)\s*\))(?:\s*by\s+([^\s|]+))?/i);
		if (!match) return null;
		return { group: match[2] || null, name: match[1] ? "dc" : "count", title: match[1] ? "서로 다른 " + match[1] + " 수" : "이벤트 수" };
	}

	function render() {
		const { page, data } = current;
		const { items, total, histogram, facets } = data;
		const stats = readStats();
		const field = stats && stats.group;
		const { commands } = format.splitQuery(search.query);
		const took = " · " + format.count(data.took_ms) + "ms";

		$results.empty();
		$pager.empty();
		// 막대가 한 칸이거나 결과가 1건 이하면 막대그래프가 알려 주는 것이 없다. 건수는 요약 줄에 있다.
		const hidden = total <= 1 || histogram.buckets.length <= 1;
		if (search.picked) {
			$results.append($("<p>").addClass("note picked").append("막대에서 고른 구간입니다. ", total === 0 || !hidden ? "" :
				(histogram.buckets.length <= 1 ? "구간이 하나뿐이라" : "결과가 1건뿐이라") + " 막대그래프는 숨겼습니다. ",
			// 두 번 누르면 두 번 돌아간다. 꺼진 버튼은 focus를 잃으므로 결과가 오면 결과 요약으로 보낸다.
			button("이전 기간으로").on("click", function (event) {
				if (event.detail > 1) return; // 두 번 누른 둘째가, 돌아가 새로 그린 화면의 이 버튼에 닿았다.
				this.disabled = refocus = true;
				history.back();
			})));
		}
		if (total === 0) {
			$status.text("이벤트 0건" + took);
			$results.append($("<p>").addClass("empty").text("조건에 맞는 이벤트가 없습니다. 기간을 넓히거나 조건을 줄여 보세요."));
			return;
		}

		// 커서가 없는 정렬과 집계는 페이지 크기에서 잘리며, API가 이를 알려 주지 않는다.
		const cut = !/^$|\|\s*limit/i.test(commands) && (!stats || field) &&
			(field ? items.length === prefs.size : page === 0 && !data.next_cursor && total > items.length);

		let text = "이벤트 " + format.count(total) + "건";
		if (field) {
			text += " · 그룹 " + format.count(items.length) + "개" + (cut ? " 이상" : "");
		} else if (items.length && items[0].id) {
			const first = page * prefs.size;
			text += " 중 " + format.count(first + 1) + "~" + format.count(first + items.length) + "번째";
		}
		$status.text(text + took);

		if (cut) {
			$results.append($("<p>").addClass("note").text("앞 " + format.count(items.length) +
				(field ? "개 그룹만 표시합니다. 더 있을 수 있습니다." : "건만 표시합니다. 이 정렬은 다음 페이지가 없습니다.") +
				" 더 보려면 페이지 크기를 늘리거나 조건을 더하세요."));
		}

		const $facets = $("<details>").attr("id", "search-facets").prop("open", facetsOpen ?? !matchMedia("(max-width: 720px)").matches)
			.append($("<summary>").text("분포"), Object.keys(facets).map(function (name) { return facet(name, facets[name]); }));
		const $list = $("<div>").addClass("search-list").append(table(data));
		if (page > 0 || data.next_cursor) {
			$list.append(pager(page, data.next_cursor));
			$pager.append(pager(page, data.next_cursor, true).children());
		}
		if (!hidden) {
			// 구간이 1초면 더 좁힐 수 없다.
			const finest = histogram.interval_seconds <= 1;
			const chart = format.histogram(finest ? null : narrow, finest ? "가장 짧은 구간이라 더 좁힐 수 없습니다" : "막대를 누르거나 Enter로 그 구간만 보기");
			chart.draw(histogram, search.from, search.to);
			$results.append(chart.$el);
		}
		$results.append($("<div>").addClass("search-columns-layout").append($facets, $list));
	}

	// top은 결과 요약 줄의 것이다.
	function pager(page, next, top) {
		// 두 번 누른 둘째는 받지 않는다. 응답이 빠르면 새로 그린 같은 자리의 버튼에 닿아 두 페이지를 넘긴다. 키보드의 click은 detail이 0이다.
		const go = function (to) {
			return function (event) {
				if (event.detail > 1) return;
				topFocus = top ? this.textContent : null;
				run(to);
			};
		};
		return $("<div>").addClass("pager").append(
			button("이전").prop("disabled", page === 0).on("click", go(page - 1)),
			$("<span>").text((page + 1) + "페이지"),
			button("다음").prop("disabled", !next).on("click", go(page + 1)));
	}

	// 누르면 query로 검색하는 값이다. query가 null이면 조건으로 만들 수 없는 값이라 누를 수 없다.
	function valueButton($content, query) {
		if (query === null) return $("<span>").addClass("value").attr("title", "검색 조건으로 만들 수 없는 값").append($content);
		return button("").addClass("value").attr("title", "조건에 추가").append($content).on("click", function () { searchFor(query); });
	}

	function withCondition(field, value) {
		const extra = format.condition(field, value);
		return extra === null ? null : format.addCondition(search.query, extra);
	}

	function facet(name, values) {
		// 심각도는 건수가 아니라 높은 순서로 읽는다.
		if (name === "severity") values = values.toSorted(function (a, b) { return b.value - a.value; });
		return $("<section>").append($("<h3>").text(name), $("<ul>").append(values.map(function (item) {
			return $("<li>").append(valueButton(format.valueText(name, item.value), withCondition(name, item.value)),
				$("<span>").addClass("number").text(format.count(item.count)));
		})));
	}

	function table(data) {
		const stats = readStats();
		const field = stats && stats.group;
		const { items } = data;
		let head, rows;
		if (field) {
			head = [$("<th>").text(field), $("<th>").addClass("number").text(stats.title)];
			rows = items.map(function (group) {
				// 그룹을 누르면 집계를 빼고 그 그룹의 이벤트를 보여 준다.
				const extra = format.condition(field, group.key);
				const query = extra === null ? null : format.addCondition(format.splitQuery(search.query).filter, extra);
				return $("<tr>").append($("<td>").append(valueButton(format.valueText(field, group.key), query)),
					$("<td>").addClass("number").text(format.count(group[stats.name])));
			});
		} else if (stats) {
			head = [$("<th>").addClass("number").text(stats.title)];
			rows = [$("<tr>").append($("<td>").addClass("number").text(format.count(items[0][stats.name])))];
		} else {
			head = [$("<th>").text("timestamp (" + format.utcOffset(search.to) + ")"),
				...prefs.columns.map(function (name) { return $("<th>").addClass("col-" + name).text(name); })]; // 옆 상세가 열리면 CSS가 열을 숨긴다.
			rows = items.map(eventRow);
		}
		// 화면보다 긴 영역은 focus가 와도 브라우저가 스크롤하지 않는다. 윗변이 고정된 머리글 뒤에 있으면 꺼낸다. 마우스로 누른 것은 옮기지 않는다.
		// 다른 창에 다녀와 focus가 다시 온 것(relatedTarget 없음)도 옮기지 않는다. 읽던 자리를 잃는다.
		const $wrap = $("<div>").attr({ id: "search-table", role: "region", "aria-label": "검색 결과", tabindex: 0 }).on("focus", function (event) {
			if (event.relatedTarget && this.matches(":focus-visible") && this.getBoundingClientRect().top < $(".app-header")[0].getBoundingClientRect().bottom) this.scrollIntoView();
		}).append(
			$("<table>").append($("<thead>").append($("<tr>").append(head.map(function ($th) { return $th.attr("scope", "col"); }))),
				$("<tbody>").append(rows)));
		fitting.disconnect(); // 앞의 표는 버린다.
		fitting.observe($wrap[0]);
		fitting.observe($wrap[0].firstChild);
		return $wrap;
	}

	function eventRow(event) {
		return $("<tr>").addClass("event").append(
			$("<td>").append(button(format.time(event.timestamp)).addClass("time").attr("aria-haspopup", "dialog")),
			prefs.columns.map(function (name) {
				const value = event[name];
				const $cell = $("<td>").addClass("cell-" + name);
				if (value === undefined) return $cell;
				if (name === "severity") return $cell.append(format.severity(value));
				if (name === "ingested_at") return $cell.text(format.time(value));
				return $cell.text(format.clip(Array.isArray(value) ? value.join(", ") : value));
			}),
		).on("click", function (click) {
			const $button = $(this).find("button");
			// 값을 복사하려고 끌어서 고른 것이면 열지 않는다.
			if (click.target !== $button[0] && !getSelection().isCollapsed) return;
			$button.trigger("focus"); // 상세를 닫으면 브라우저가 focus를 여기로 돌려준다.
			openEvent(event, click.detail > 0 ? $button[0] : null);
		});
	}

	// ---- 내보내기 ----

	function showExport() {
		$("#export-csv, #export-json").prop("disabled", !!exporting || !current || current.data.total === 0);
		$("#export-cancel").prop("hidden", !exporting);
	}

	function endExport($content) {
		const focused = document.activeElement === $("#export-cancel")[0];
		exporting = null;
		$("#export-progress").text("");
		showExport();
		$("#export-result").empty().append($content);
		if (focused) $("#export-result").trigger("focus"); // 취소 버튼이 사라졌다.
	}

	function stopExport(reason) {
		exporting.abort();
		endExport($("<p>").addClass("note").text(reason));
	}

	// 기간은 화면의 결과를 만든 것으로 고정한다. 화면에서 페이지를 넘겨도 그대로 이어 받는다.
	function startExport(kind) {
		const { commands } = format.splitQuery(search.query);
		const stats = readStats();
		const limit = commands.match(/\|\s*limit\s+(\d+)/i);
		runExport({
			kind: kind, query: search.query, from: search.from, to: search.to,
			stats: stats, group: stats && stats.group, limit: limit && Number(limit[1]),
			paged: !/\|\s*(stats|limit)\s|\|\s*sort\s+(?!timestamp\s)/i.test(commands), // 서버의 Query.Paged와 같다.
			parts: [], rows: 0, bytes: 0, total: 0, size: EXPORT_PAGE, cursor: undefined, done: false,
			cut: "", // 다 받지 못한 이유. "cap"(상한), "sort"(이어 읽을 수 없는 정렬), "arrived"(받는 동안 들어온 이벤트)
		});
	}

	// job을 끝까지 읽어 파일로 준다. 실패하면 읽은 데까지 job에 남아, 다시 시도하면 이어 읽는다.
	async function runExport(job) {
		const { signal } = exporting = new AbortController();
		$("#export-result").empty().append($("<p>").addClass("note").text("결과를 받는 중입니다."));
		showExport();
		$("#export-cancel").trigger("focus"); // 누른 버튼은 쓸 수 없게 됐다.
		try {
			while (!job.done && !signal.aborted) await readExport(job, signal);
			if (signal.aborted) return;
			save(job);
		} catch (error) {
			if (signal.aborted) return;
			// 요청이 아니라 변환이 실패하면 title이 없다.
			const shown = error.title ? error : { title: "파일을 만들지 못함", message: "브라우저의 메모리가 부족할 수 있습니다. 기간을 좁혀 다시 받으세요." };
			endExport(format.errorBox({ ...shown, message: shown.message + " 파일은 만들지 않았습니다." },
				!error.title || error.status === 400 ? null : function () { runExport(job); }));
			return;
		}
		endExport($("<p>").append($("<span>").addClass(job.cut ? "state state-warning" : "").text(exportSummary(job))));
	}

	async function readExport(job, signal) {
		const $progress = $("#export-progress");
		const asked = Math.min(job.size, EXPORT_ROWS - job.rows);
		$progress.text(format.count(job.rows) + (job.total ? " / " + format.count(job.total) : "") + (job.stats ? "행" : "건"));
		const single = job.stats && !job.group; // 수 하나는 page_size를 줄여도 그대로다.
		let reply;
		for (let busy = 1; !reply; busy++) {
			try {
				reply = await api.searchText({ query: job.query, from: job.from, to: job.to, page_size: asked, cursor: job.cursor }, signal);
			} catch (error) {
				if (signal.aborted) return;
				if (error.status === 429 && busy < EXPORT_BUSY) {
					$progress.text("서버가 바빠 " + error.retryAfter + "초 기다리는 중");
					await new Promise(function (resolve) { setTimeout(resolve, error.retryAfter * 1000); });
					if (signal.aborted) return;
				} else if (asked > 1 && !job.limit && (EXPORT_LARGE.includes(error.code) && !single || job.paged && EXPORT_SLOW.includes(error.code))) {
					job.size = Math.floor(asked / 4) || 1; // 커서는 그대로 쓸 수 있다.
					return;
				} else {
					// 이어 읽을 수 없으면 줄인 크기가 곧 결과의 크기다. 다시 시도할 때는 처음 크기로 읽는다.
					if (!job.paged) job.size = EXPORT_PAGE;
					throw error;
				}
			}
		}
		if (signal.aborted) return;

		const { data, text } = reply;
		const part = new Blob([job.kind === "csv" ? csvPart(job, data.items, text) : jsonPart(job, text)]);
		job.total = data.total;
		if (job.bytes + part.size > EXPORT_MIB << 20) {
			job.done = true;
			job.cut = "cap";
			return;
		}
		job.parts.push(part); // Blob으로 두면 문자열을 붙들지 않는다.
		job.bytes += part.size;
		job.rows += data.items.length;
		job.cursor = data.next_cursor || undefined;
		job.size = Math.min(asked * 2, EXPORT_PAGE);
		// 끝까지 읽어도 마지막 total보다 적을 수 있다. limit은 사용자가 정한 것이라 잘린 것으로 보지 않는다.
		if (job.cursor) job.cut = job.rows >= EXPORT_ROWS ? "cap" : "";
		else if (!job.stats && !job.limit && data.total > job.rows) job.cut = job.paged ? "arrived" : "sort";
		job.done = !job.cursor || !!job.cut;
		job.asked = asked;
	}

	function itemsText(text) { return Object.fromEntries(format.jsonMembers(text)).items; }

	// 응답의 원문을 그대로 잇는다. 해석했다가 다시 쓰면 큰 수와 이름이 겹치는 키가 달라진다.
	function jsonPart(job, text) {
		const items = itemsText(text).slice(1, -1);
		return items && (job.rows ? ",\n" : "") + items;
	}

	function csvPart(job, items, text) {
		const header = job.stats ? [job.group, job.stats.name].filter(Boolean) : [...DETAIL_FIELDS, "attributes"];
		const sources = job.stats ? [] : format.jsonItems(itemsText(text));
		const lines = items.map(function (item, i) {
			if (job.stats) return format.csvRow(job.group ? [item.key, item[job.stats.name]] : [item[job.stats.name]]);
			const { attributes } = Object.fromEntries(format.jsonMembers(sources[i]));
			return format.csvRow([...DETAIL_FIELDS.map(function (name) {
				return name === "tags" && item.tags ? JSON.stringify(item.tags) : item[name];
			}), attributes]);
		});
		return (job.parts.length ? "" : "\uFEFF" + format.csvRow(header)) + lines.join(""); // BOM이 있어야 Excel이 UTF-8로 읽는다.
	}

	function save(job) {
		const csv = job.kind === "csv";
		const url = URL.createObjectURL(csv ? new Blob(job.parts, { type: "text/csv" }) :
			new Blob(["[", ...job.parts, "]\n"], { type: "application/json" }));
		const name = [job.from, job.to].map(function (at) { return new Date(at).toISOString().slice(0, 19).replace(/[-:]/g, ""); }).join("-");
		$("<a>").attr({ href: url, download: "minisiem-" + name + (job.cut ? "-partial" : "") + "." + job.kind })[0].click();
		setTimeout(function () { URL.revokeObjectURL(url); }, 60 * 1000); // 저장을 시작하기 전에 지우면 받지 못한다.
	}

	function exportSummary(job) {
		const rows = format.count(job.rows), total = format.count(job.total);
		if (job.stats) {
			if (!job.group) return "집계 결과를 저장했습니다.";
			// 그룹의 전체 수는 응답에 없다. 요청한 수만큼 왔으면 더 있는지 알 수 없다.
			const most = job.limit || job.asked;
			return "그룹 " + rows + "개를 저장했습니다." + (job.rows < most ? "" : " " + format.count(most) +
				"개까지만 받아 그룹이 더 있을 수 있습니다. 더 있는지는 API가 알려 주지 않습니다.");
		}
		if (job.cut === "arrived") {
			return "이벤트 " + total + "건 중 " + rows + "건을 저장했습니다. 받는 동안 들어온 이벤트가 빠졌습니다. " +
				"이벤트가 계속 들어오는 기간이면 다시 받아도 빠지니, 기간을 직접 지정해 끝 시각을 몇 분 앞으로 잡으세요.";
		}
		if (job.cut) {
			return "이벤트 " + total + "건 중 앞 " + rows + "건만 저장했습니다. " + (job.cut === "cap" ?
				"한 번에 " + format.count(EXPORT_ROWS) + "건, " + EXPORT_MIB + "MiB까지 받습니다. 기간을 나눠 받으세요." :
				"이 정렬은 이어 받을 수 없습니다. 시각으로 정렬하거나 조건을 더하세요.");
		}
		if (job.limit && job.total > job.rows) return "이벤트 " + total + "건 중 검색식의 limit에 따라 앞 " + rows + "건을 저장했습니다.";
		return "이벤트 " + rows + "건을 모두 저장했습니다.";
	}

	// ---- 상세 ----

	// from은 마우스로 누른 시각 버튼이거나 ∧∨ 버튼이다. 키보드로 열었거나 다시 시도이면 없다.
	function openEvent(event, from) {
		if (reading) reading.abort();
		const { signal } = reading = new AbortController();
		const $body = $("#event-body").empty().append($("<p>").attr("role", "status").text("이벤트를 불러오는 중…"));
		const dialog = $drawer[0];
		opened = event;
		keepPlace(function () {
			if (!dialog.open) side.show();
			mark();
		});
		dialog.scrollTop = 0; // 다른 이벤트는 맨 위에서 시작한다.
		// 옆 상세에서 마우스로 누르면 focus를 줄에 둔다. 줄을 차례로 눌러 보는 흐름을 끊지 않는다.
		// ∧∨는 눌러서 disabled가 되지 않았으면 그 버튼에 둔다. 나머지는 닫기로 옮긴다. 다시 시도 버튼은 위에서 사라졌다.
		if (from && !from.disabled && (dialog.contains(from) || !dialog.matches(":modal"))) from.focus({ preventScroll: true });
		else $("#event-close").trigger("focus");
		if (from && dialog.contains(from)) openedRow()[0].scrollIntoView({ block: "nearest" });
		api.eventText(event.id, event.timestamp, signal).then(function (text) {
			if (!signal.aborted) $body.empty().append(eventDetail(text));
		}, function (error) {
			if (!signal.aborted) $body.empty().append(format.errorBox(error, function () { openEvent(event); }).attr("role", "alert"));
		});
	}

	function row(name, $values) {
		return [$("<dt>").text(name), $("<dd>").append($values)];
	}

	// 값만 클립보드에 넣는다. 검색은 바꾸지 않는다. https나 localhost가 아니면 클립보드를 쓸 수 없어 버튼을 그리지 않는다.
	function copyButton(name, value, $said) {
		if (!navigator.clipboard) return null;
		const what = name === "message" ? "message" : name + " 값";
		return button("복사").addClass("copy").attr("aria-label", what + " 복사").on("click", function () {
			const $button = $(this);
			navigator.clipboard.writeText(String(value)).then(function () { return "복사함"; }, function () { return "복사하지 못함"; }).then(function (done) {
				$button.text(done);
				$said.text(what + " " + done);
				clearTimeout($button.data("back")); // 1.5초 안에 다시 누르면 앞의 것이 글을 일찍 되돌린다.
				$button.data("back", setTimeout(function () {
					$button.text("복사");
					$said.empty(); // 같은 값을 다시 복사하면 같은 글이라, 비워 두어야 낭독기가 다시 읽는다.
				}, 1500));
			});
		});
	}

	// 이벤트 시각과 수집 시각의 차이. "수집 1.8초 뒤"
	function ingestLag(event) {
		const lag = new Date(event.ingested_at) - new Date(event.timestamp);
		if (isNaN(lag)) return "";
		const tenths = Math.round(Math.abs(lag) / 100), text = tenths < 600 ? tenths / 10 + "초" : format.duration(tenths * 100); // 59.96초는 "60초"가 아니라 "1분"
		return lag < 0 ? "수집보다 " + text + " 늦은 시각" : "수집 " + text + " 뒤";
	}

	// 옆 상세를 연 동안 남는 열의 안내. 열 선택에서 끈 열은 남지 않는다. host는 1366px부터다(CSS).
	function narrowNote() {
		// append는 한 겹의 배열만 푼다. 겹치면 안의 요소가 글자("[object Object]")가 된다.
		return ["상세를 연 동안에는 표에 시각, 심각도", ...["src_ip", "host"].filter(function (name) { return prefs.columns.includes(name); })
			.map(function (name) { return name === "host" ? $("<span>").addClass("from-1366").text(", host") : ", " + name; }),
		", message 열만 보입니다. 분포와 다른 열은 닫으면 돌아옵니다."];
	}

	function eventDetail(text) {
		const source = Object.fromEntries(format.jsonMembers(text));
		const event = JSON.parse(text);
		const $said = $("<p>").addClass("visually-hidden").attr("role", "status");

		const field = function (name, copy) {
			return row(name, [].concat(event[name]).map(function (value) {
				const time = name === "timestamp" || name === "ingested_at";
				const $value = valueButton($("<span>").text(time ? format.time(value) : value), withCondition(name, value));
				return time ? [$value, $("<small>").text(value)] : copy ? [$value, copyButton(name, value, $said)] : $value;
			}).flat());
		};
		const has = function (name) { return event[name] !== undefined; };
		// 묶음 사이를 띄운다. 값이 없는 묶음은 줄을 남기지 않는다.
		const key = KEY_FIELDS.map(function (names) { return names.filter(has); }).filter(function (names) { return names.length; })
			.flatMap(function (names, i) {
				const cells = names.flatMap(function (name) { return field(name, true); });
				if (i) cells.slice(0, 2).forEach(function ($cell) { $cell.addClass("group-start"); });
				return cells;
			});

		const attributes = flatten(source.attributes, "attributes.");
		const rest = attributes.length - MAX_ATTRIBUTES;
		const $attributes = $("<dl>").append(attributes.slice(0, MAX_ATTRIBUTES).flatMap(function ([path, json]) {
			const value = json[0] === '"' ? JSON.parse(json) : json;
			// 빈 문자열은 값이 없는 이벤트와 구분되지 않고, 배열과 null은 같은 값을 찾는 조건이 없다.
			const plain = value !== "" && json !== "null" && !/^[[{]/.test(json);
			return row(path, valueButton($("<span>").text(value), plain ? withCondition(path, value) : null));
		}));

		const at = new Date(event.timestamp).getTime();
		const nearby = { from: new Date(at - RELATED_SPAN).toISOString(), to: new Date(at + RELATED_SPAN).toISOString() };
		const newSearch = function (text, params, note) {
			return $("<li>").append($("<a>").attr("href", format.link("search", params)).text(text).on("click", closeDrawer), " · " + note);
		};
		const related = [
			newSearch("앞뒤 5분의 모든 이벤트", { q: "", from: new Date(at - AROUND_SPAN).toISOString(), to: new Date(at + AROUND_SPAN).toISOString() }, "조건 없음"),
			...RELATED_FIELDS.filter(function (name) { return event[name]; }).map(function (name) {
				const query = format.condition(name, event[name]);
				return newSearch(query, { q: query, ...nearby }, "앞뒤 30분");
			})];
		return [
			$("<p>").addClass("event-head").append(
				has("severity") ? valueButton(format.severity(event.severity), withCondition("severity", event.severity)) : null,
				$("<span>").addClass("mono").text(format.time(event.timestamp)), $("<small>").text(ingestLag(event))),
			// 폭이 바뀌어 상세를 다시 열 때 이 목록의 자리를 지킨다. 본문의 첫 dl이어야 한다.
			$("<dl>").addClass("event-key").append(key),
			has("message") ? $("<div>").addClass("event-message").append(
				valueButton($("<span>").text(event.message), withCondition("message", event.message)), copyButton("message", event.message, $said)) : null,
			$said,
			$("<p>").addClass("note").text("밑줄 친 값을 누르면 지금 검색에 조건으로 더합니다." +
				(navigator.clipboard ? " 복사는 값만 클립보드에 넣고 검색을 바꾸지 않습니다." : "")),
			$("<p>").attr("id", "search-narrow-note").addClass("note").append(narrowNote()),
			$("<p>").attr("id", "search-wide-note").addClass("note").text("상세를 연 동안에는 분포를 숨깁니다. 닫으면 돌아옵니다."),
			$("<h3>").append("새 검색 ", $("<small>").text("지금 조건을 버리고 아래 조건으로 다시 찾습니다")),
			$("<ul>").addClass("event-related").append(related),
			$("<h3>").text("나머지 필드"),
			$("<dl>").append(REST_FIELDS.filter(has).flatMap(function (name) { return field(name); })),
			$("<h3>").text("attributes"),
			attributes.length ? $attributes.addClass("event-attributes") : $("<p>").text("없음"),
			rest > 0 ? $("<p>").addClass("note").text(format.count(rest) + "개가 더 있습니다. 원본 JSON에서 확인하세요.") : null,
			$("<h3>").text("원본 JSON"),
			$("<pre>").attr({ tabindex: 0, "aria-label": "원본 JSON" }).text(format.prettyJSON(source.raw)),
		];
	}

	// attributes를 검색에 쓰는 경로와 값의 원문으로 펼친다.
	function flatten(json, prefix) {
		return format.jsonMembers(json).flatMap(function ([key, value]) {
			return /^\{\s*"/.test(value) ? flatten(value, prefix + key + ".") : [[prefix + key, value]];
		});
	}

	MiniSIEM.views.search = { open: open, update: update, close: close };
})();
