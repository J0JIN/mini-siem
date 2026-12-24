// Search 화면. 검색식(q)과 기간(range 또는 from, to)은 주소에, 열과 페이지 크기는 브라우저에 저장한다.
(function () {
	const { api, format } = MiniSIEM;

	const HOUR = 3600 * 1000;
	const RANGES = { "15m": HOUR / 4, "1h": HOUR, "4h": 4 * HOUR, "24h": 24 * HOUR, "7d": 7 * 24 * HOUR, "30d": 30 * 24 * HOUR };
	const DEFAULT_RANGE = "1h";
	const PAGE_SIZES = [50, 100, 200, 500, 1000];

	const COLUMNS = ["severity", "source_type", "source", "host", "category", "action", "src_ip", "dst_ip", "username",
		"process_name", "event_code", "tags", "message", "ingested_at", "id"];
	const DEFAULT_COLUMNS = ["severity", "source_type", "host", "action", "src_ip", "username", "message"];
	const DETAIL_FIELDS = ["timestamp", "ingested_at", "id", "tenant_id", "source_type", "source", "host", "severity", "category",
		"action", "message", "src_ip", "dst_ip", "username", "process_name", "event_code", "tags"];
	const RELATED_FIELDS = ["src_ip", "dst_ip", "username", "host", "process_name"];
	const RELATED_SPAN = HOUR / 2;
	const MAX_ATTRIBUTES = 500; // 이벤트 하나에 수만 개가 있을 수 있다. 나머지는 원본 JSON에서 본다.

	const PREFS_KEY = "minisiem.search";

	// 고정된 틀이다. 값은 넣지 않고, 아래에서 모두 텍스트로 채운다.
	const TEMPLATE = `
		<form id="search-form" novalidate>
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
				<li><code>source_type=auth severity>=3 "failed password"</code> 조건은 공백으로 잇고, 모두 맞는 이벤트를 찾습니다. OR와 괄호는 없습니다.</li>
				<li><code>action!=failure</code> 값이 없는 이벤트도 나옵니다. <code>host=""</code>는 값이 없는 이벤트입니다.</li>
				<li><code>&gt; &gt;= &lt; &lt;=</code>는 severity와 시각에만 씁니다.</li>
				<li>공백이나 기호가 든 값은 큰따옴표로 감싸고, 안의 <code>"</code>와 <code>\\</code>는 <code>\\"</code>, <code>\\\\</code>로 씁니다.</li>
				<li>메시지는 단어 단위로 찾습니다. 한국어는 띄어쓰기 단위라 <code>로그인</code>으로 <code>로그인이</code>를 찾지 못합니다.</li>
				<li><code>attributes.dst_port=443</code> 정규화되지 않은 필드는 경로로 찾습니다.</li>
				<li><code>| stats count by src_ip</code>, <code>| sort severity desc</code>, <code>| limit 50</code>은 조건 뒤에 씁니다.</li>
				<li>기간의 시작은 포함하고 끝은 포함하지 않습니다. 최대 30일입니다.</li>
			</ul>
		</details>
		<div id="search-error" role="alert"></div>
		<div class="search-bar">
			<p id="search-status" role="status" tabindex="-1"></p>
			<details id="search-columns"><summary>열 선택</summary><div></div></details>
			<label>페이지 크기 <select id="search-size"></select></label>
		</div>
		<div id="search-results"></div>
		<dialog id="event-drawer" aria-labelledby="event-title">
			<div class="drawer">
				<header><h2 id="event-title">이벤트 상세</h2><button type="button" id="event-close">닫기</button></header>
				<div id="event-body"></div>
			</div>
		</dialog>`;

	let $results, $status, $error, $drawer;
	let prefs;
	let search;      // 지금 주소의 검색. { params, query, from, to }
	let shown;       // 폼에 넣은 값. 사용자가 고쳤는지 비교한다.
	let cursors;     // 페이지마다의 커서. 이벤트는 현재 페이지만 둔다.
	let current;     // 화면에 있는 페이지. { page, data }. 응답을 기다리는 동안은 null이다.
	let searching, reading; // 진행 중인 검색과 상세 조회의 AbortController
	let refocus;     // 다시 그리면서 사라질 요소에 focus가 있었다.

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
		prefs = loadPrefs();
		search = current = null;
		refocus = false;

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
		});
		for (const size of PAGE_SIZES) $("#search-size").append($("<option>").val(size).text(format.count(size) + "건"));
		$("#search-size").val(prefs.size).on("change", function () {
			prefs.size = Number(this.value);
			savePrefs();
			cursors = [undefined];
			run(0);
		});

		$("#event-close").on("click", closeDrawer);
		$drawer.on("click", function (event) { if (event.target === this) closeDrawer(); }) // 바깥을 누름
			.on("close", function () { if (!this.open) reading.abort(); }); // 이 이벤트는 늦게 온다. 그사이 다시 열었을 수 있다.
	}

	function close() {
		searching.abort();
		closeDrawer();
	}

	function closeDrawer() {
		// close 이벤트를 기다리지 않는다. 화면을 떠나면 그 전에 DOM이 없어진다.
		if (reading) reading.abort();
		if ($drawer[0].open) $drawer[0].close();
	}

	function showCustom() { $(".search-custom").toggle($("#search-range").val() === "custom"); }

	function update(params) {
		closeDrawer();
		const query = params.get("q") || "";
		let from = params.get("from"), to = params.get("to"), range = "custom";
		if (from === null || to === null) {
			range = Object.hasOwn(RANGES, params.get("range")) ? params.get("range") : DEFAULT_RANGE;
			// 끝은 포함하지 않으므로 올림해야 방금 들어온 이벤트가 빠지지 않는다.
			const end = Math.ceil(Date.now() / 1000) * 1000;
			from = new Date(end - RANGES[range]).toISOString();
			to = new Date(end).toISOString();
		}
		search = { params: range === "custom" ? { from: from, to: to } : { range: range }, query: query, from: from, to: to };

		$("#search-q").val(query);
		$("#search-range").val(range);
		$("#search-from").val(format.time(from).replace(" ", "T"));
		$("#search-to").val(format.time(to).replace(" ", "T"));
		showCustom();
		// textarea와 날짜 입력은 줄바꿈이나 형식을 바꿔 돌려주므로, 넣은 값이 아니라 돌려받은 값을 기억한다.
		shown = { query: $("#search-q")[0].value, from: $("#search-from").val(), to: $("#search-to").val() };
		MiniSIEM.showRange(from, to);

		cursors = [undefined];
		run(0);
	}

	function submit() {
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
					return;
				}
				params[name] = value === shown[name] ? search[name] : at.toISOString();
			}
		}
		MiniSIEM.go("search", params);
	}

	function searchFor(query) { MiniSIEM.go("search", { q: query, ...search.params }); }

	// ---- 검색 ----

	function run(page) {
		if (searching) searching.abort();
		const { signal } = searching = new AbortController();
		current = null;
		refocus = refocus || $results[0].contains(document.activeElement) || $error[0].contains(document.activeElement);
		$error.empty();
		$("#search-q").removeAttr("aria-invalid");
		$status.text("검색 중…");
		$results.attr("aria-busy", "true").prop("inert", true); // 이전 결과는 흐리게 남기고 누를 수 없게 한다.

		api.search({ query: search.query, from: search.from, to: search.to, page_size: prefs.size, cursor: cursors[page] }, signal)
			.then(function (data) {
				if (signal.aborted) return;
				current = { page: page, data: data };
				cursors[page + 1] = data.next_cursor;
				render();
				settle();
			}, function (error) {
				if (signal.aborted) return;
				$results.empty();
				$status.text("검색하지 못했습니다.");
				showError(error, function () { run(page); });
				settle();
			});
	}

	function settle() {
		$results.removeAttr("aria-busy").prop("inert", false);
		// 기다리는 동안 사용자가 다른 곳으로 옮긴 focus는 가져오지 않는다.
		if (refocus && document.activeElement === document.body) $status.trigger("focus");
		refocus = false;
	}

	function showError(error, retry) {
		// 검색식과 요청의 오류는 그대로 다시 보내도 결과가 같다.
		const $box = format.errorBox(error, error.status === 400 ? null : retry);
		if (error.code === "invalid_query") {
			// 위치는 1부터 세는 문자 수다. 식의 끝을 가리킬 수도 있다.
			const chars = Array.from(search.query);
			const before = chars.slice(0, error.details.position - 1).join("");
			const at = chars[error.details.position - 1] || "";
			$box.children("strong").text("검색식 오류");
			$box.children("p").text(error.details.position + "번째 글자: " + error.details.reason);
			$box.children("p").after($("<pre>").append(document.createTextNode(before), $("<mark>").text(at.trim() ? at : at + "\u00a0"),
				document.createTextNode(chars.slice(error.details.position).join(""))));
			const input = $("#search-q").attr("aria-invalid", "true")[0];
			if (input.value === search.query) input.setSelectionRange(before.length, before.length + at.length);
		}
		$error.empty().append($box);
	}

	// ---- 결과 ----

	function groupField() {
		const match = format.splitQuery(search.query).commands.match(/^\|\s*stats\s+count\s+by\s+([^\s|]+)/i);
		return match ? match[1] : null;
	}

	function render() {
		const { page, data } = current;
		const { items, total, histogram, facets } = data;
		const field = groupField();
		const { commands } = format.splitQuery(search.query);
		const took = " · " + format.count(data.took_ms) + "ms";

		$results.empty();
		if (total === 0) {
			$status.text("이벤트 0건" + took);
			$results.append($("<p>").addClass("empty").text("조건에 맞는 이벤트가 없습니다. 기간을 넓히거나 조건을 줄여 보세요."));
			return;
		}

		// 커서가 없는 정렬과 집계는 페이지 크기에서 잘리며, API가 이를 알려 주지 않는다.
		const cut = !/^$|\|\s*(limit|stats\s+count\s*$)/i.test(commands) &&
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

		const $facets = $("<details>").attr("id", "search-facets").prop("open", !matchMedia("(max-width: 720px)").matches)
			.append($("<summary>").text("분포"), Object.keys(facets).map(function (name) { return facet(name, facets[name]); }));
		const $list = $("<div>").addClass("search-list").append(table(data));
		if (page > 0 || data.next_cursor) $list.append(pager(page, data.next_cursor));
		$results.append(histogramChart(histogram), $("<div>").addClass("search-columns-layout").append($facets, $list));
	}

	function pager(page, next) {
		return $("<div>").addClass("pager").append(
			button("이전").prop("disabled", page === 0).on("click", function () { run(page - 1); }),
			$("<span>").text((page + 1) + "페이지"),
			button("다음").prop("disabled", !next).on("click", function () { run(page + 1); }));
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

	function valueText(field, value) {
		if (value === null || value === "") return $("<i>").text("(값 없음)");
		return field === "severity" ? format.severity(value) : $("<span>").text(format.clip(String(value)));
	}

	function facet(name, values) {
		return $("<section>").append($("<h3>").text(name), $("<ul>").append(values.map(function (item) {
			return $("<li>").append(valueButton(valueText(name, item.value), withCondition(name, item.value)),
				$("<span>").addClass("number").text(format.count(item.count)));
		})));
	}

	function table(data) {
		const field = groupField();
		const { items } = data;
		let head, rows;
		if (field) {
			head = [$("<th>").text(field), $("<th>").addClass("number").text("이벤트 수")];
			rows = items.map(function (group) {
				// 그룹을 누르면 집계를 빼고 그 그룹의 이벤트를 보여 준다.
				const extra = format.condition(field, group.key);
				const query = extra === null ? null : format.addCondition(format.splitQuery(search.query).filter, extra);
				return $("<tr>").append($("<td>").append(valueButton(valueText(field, group.key), query)),
					$("<td>").addClass("number").text(format.count(group.count)));
			});
		} else if (items.length && !items[0].id) { // stats count
			head = [$("<th>").addClass("number").text("이벤트 수")];
			rows = [$("<tr>").append($("<td>").addClass("number").text(format.count(items[0].count)))];
		} else {
			head = ["timestamp (" + format.utcOffset(search.to) + ")", ...prefs.columns].map(function (name) { return $("<th>").text(name); });
			rows = items.map(eventRow);
		}
		return $("<div>").attr({ id: "search-table", role: "region", "aria-label": "검색 결과", tabindex: 0 }).append(
			$("<table>").append($("<thead>").append($("<tr>").append(head.map(function ($th) { return $th.attr("scope", "col"); }))),
				$("<tbody>").append(rows)));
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
			openEvent(event);
		});
	}

	// 막대를 가리키거나 화살표 키로 옮기면 그 구간의 건수를 글자로 보여 준다.
	function histogramChart(histogram) {
		const { buckets, interval_seconds: seconds } = histogram;
		const max = Math.max(1, ...buckets.map(function (b) { return b.count; }));
		const unit = seconds % 3600 === 0 ? seconds / 3600 + "시간" : seconds % 60 === 0 ? seconds / 60 + "분" : seconds + "초";
		const idle = "구간 " + unit + " · 최대 " + format.count(max) + "건";
		const $readout = $("<p>").addClass("histogram-readout").text(idle);
		const $slots = buckets.map(function (b) {
			return $("<div>").append($("<div>").css("height", b.count ? Math.max(3, b.count / max * 100) + "%" : 0));
		});
		let index = -1;

		function label(i) {
			const start = new Date(buckets[i].start);
			return format.range(start, new Date(start.getTime() + seconds * 1000)) + " · " + format.count(buckets[i].count) + "건";
		}
		function select(i) {
			if (index >= 0) $slots[index].removeClass("selected");
			index = i;
			$readout.text(i < 0 ? idle : label(i));
			if (i < 0) return;
			$slots[i].addClass("selected");
			$bars.attr({ "aria-valuenow": i, "aria-valuetext": label(i) });
		}
		const $bars = $("<div>").addClass("histogram-bars").attr({
			role: "slider", tabindex: 0, "aria-label": "시간별 이벤트 수, " + idle,
			"aria-valuemin": 0, "aria-valuemax": buckets.length - 1, "aria-valuenow": 0, "aria-valuetext": label(0),
		}).append($slots).on("mouseover", function (event) {
			const i = $slots.findIndex(function ($slot) { return $slot[0].contains(event.target); });
			if (i >= 0) select(i);
		}).on("mouseleave blur", function () { select(-1); })
			.on("focus", function () { if (index < 0) select(0); })
			.on("keydown", function (event) {
				const next = { ArrowLeft: index - 1, ArrowDown: index - 1, ArrowRight: index + 1, ArrowUp: index + 1,
					Home: 0, End: buckets.length - 1 }[event.key];
				if (next === undefined) return;
				event.preventDefault();
				select(Math.min(Math.max(next, 0), buckets.length - 1));
			});
		const ends = format.range(buckets[0].start, new Date(new Date(buckets.at(-1).start).getTime() + seconds * 1000)).split(" ~ ");
		return $("<section>").addClass("histogram").append($readout, $bars,
			$("<div>").addClass("histogram-axis").append(ends.map(function (end) { return $("<span>").text(end); })));
	}

	// ---- 상세 ----

	function openEvent(event) {
		if (reading) reading.abort();
		const { signal } = reading = new AbortController();
		const $body = $("#event-body").empty().append($("<p>").attr("role", "status").text("이벤트를 불러오는 중…"));
		if (!$drawer[0].open) $drawer[0].showModal();
		$("#event-close").trigger("focus"); // 다시 시도 버튼은 위에서 사라졌다.
		api.eventText(event.id, event.timestamp, signal).then(function (text) {
			if (!signal.aborted) $body.empty().append(eventDetail(text));
		}, function (error) {
			if (!signal.aborted) $body.empty().append(format.errorBox(error, function () { openEvent(event); }).attr("role", "alert"));
		});
	}

	function row(name, $values) {
		return [$("<dt>").text(name), $("<dd>").append($values)];
	}

	function eventDetail(text) {
		const source = Object.fromEntries(format.jsonMembers(text));
		const event = JSON.parse(text);

		const fields = DETAIL_FIELDS.filter(function (name) { return event[name] !== undefined; }).map(function (name) {
			return row(name, [].concat(event[name]).map(function (value) {
				const time = name === "timestamp" || name === "ingested_at";
				const $content = name === "severity" ? format.severity(value) : $("<span>").text(time ? format.time(value) : value);
				const $value = valueButton($content, withCondition(name, value));
				return time ? [$value, $("<small>").text(value)] : $value;
			}).flat());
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
		const related = RELATED_FIELDS.filter(function (name) { return event[name]; }).map(function (name) {
			const query = format.condition(name, event[name]);
			return $("<li>").append($("<a>").attr("href", format.link("search", { q: query, ...nearby })).text(query).on("click", closeDrawer));
		});

		return [
			$("<p>").addClass("note").text("값을 누르면 지금 검색에 조건으로 더합니다."),
			$("<dl>").append(fields.flat()),
			$("<h3>").text("attributes"),
			attributes.length ? $attributes : $("<p>").text("없음"),
			rest > 0 ? $("<p>").addClass("note").text(format.count(rest) + "개가 더 있습니다. 원본 JSON에서 확인하세요.") : null,
			$("<h3>").text("관련 검색 (앞뒤 30분)"),
			related.length ? $("<ul>").append(related) : $("<p>").text("이 이벤트에는 IP, 사용자, 호스트, 프로세스가 없습니다."),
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
