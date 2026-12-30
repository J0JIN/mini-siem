// 값을 글자로, 값을 검색 조건으로 바꾼다. 요소를 만드는 함수는 값을 항상 텍스트로 넣는다.
(function () {
	const SEVERITIES = ["", "정보", "낮음", "보통", "높음", "치명"];

	// 서버의 internal/search가 받는 필드와 한도다.
	const FIELDS = ["id", "timestamp", "ingested_at", "source_type", "source", "host", "severity", "category", "action",
		"message", "src_ip", "dst_ip", "username", "process_name", "event_code", "tags"];
	const MAX_QUERY_BYTES = 4096;
	const MAX_CONDITIONS = 50;
	const MAX_DEPTH = 32;
	const MAX_PATH_DEPTH = 32;

	function pad(n, width) { return String(n).padStart(width || 2, "0"); }

	// 브라우저 시간대의 "2026-12-24 14:33:07.120". 해석할 수 없는 값은 그대로 둔다.
	function time(value) {
		const at = new Date(value);
		if (isNaN(at)) return String(value);
		return at.getFullYear() + "-" + pad(at.getMonth() + 1) + "-" + pad(at.getDate()) + " " +
			pad(at.getHours()) + ":" + pad(at.getMinutes()) + ":" + pad(at.getSeconds()) + "." + pad(at.getMilliseconds(), 3);
	}

	// 서머타임이 있는 시간대는 시각마다 차이가 다르다. 해석할 수 없는 값은 빈 문자열이다.
	function utcOffset(value) {
		const minutes = -new Date(value).getTimezoneOffset();
		if (isNaN(minutes)) return "";
		const size = Math.abs(minutes);
		return "UTC" + (minutes < 0 ? "-" : "+") + pad(Math.floor(size / 60)) + ":" + pad(size % 60);
	}

	// 시각 하나만 주면 그 시각만 쓴다.
	function range(...times) {
		return times.map(function (at) { return time(at).replace(/\.000$/, ""); }).join(" ~ ");
	}

	// 값을 지금 읽었다는 표시. 시각은 서버의 것이다. "2026-12-24 14:33:07 기준 (UTC+09:00)"
	function readAt() {
		const now = MiniSIEM.api.now();
		return time(now).slice(0, 19) + " 기준 (" + utcOffset(now) + ")";
	}

	function count(n) { return Number(n).toLocaleString("ko-KR"); }

	// 긴 값이 표를 느리게 하지 않게 자른다. 전체 값은 상세에서 보여 준다.
	function clip(text) {
		return text.length > 300 ? text.slice(0, 300).replace(/[\uD800-\uDBFF]$/, "") + "…" : text;
	}

	function severity(n) {
		return $("<span>").addClass("severity severity-" + Number(n)).text(n + " " + (SEVERITIES[n] || ""));
	}

	const ALERT_STATUSES = { open: "열림", investigating: "조사 중", closed: "닫힘" };

	function alertStatus(status) { return ALERT_STATUSES[status] || String(status); }

	// 목록에 쓰는 Alert의 상태. 모양은 class로 고른다. $el을 주면 새로 만들지 않고 그 요소를 고친다.
	function alertState(status, $el) {
		return ($el || $("<span>")).attr("class", "alert-status status-" + status).text(alertStatus(status));
	}

	// 필드의 값을 보여 준다. 값이 없는 이벤트는 IP면 null, 나머지는 빈 문자열이다.
	function valueText(field, value) {
		if (value === null || value === "") return $("<i>").text("(값 없음)");
		return field === "severity" ? severity(value) : $("<span>").text(clip(String(value)));
	}

	// 길이를 가장 큰 단위 하나로 줄인다. "42초", "3분", "5시간", "2일"
	function duration(ms) {
		const [unit, name] = [[86400, "일"], [3600, "시간"], [60, "분"], [1, "초"]].find(function ([size]) { return ms >= size * 1000; }) || [1, "초"];
		return Math.floor(ms / 1000 / unit) + name;
	}

	// 초를 나머지 없이 쓸 수 있는 가장 큰 단위로 바꾼다. "90초", "5분", "24시간"
	function interval(seconds) {
		return seconds % 3600 === 0 ? seconds / 3600 + "시간" : seconds % 60 === 0 ? seconds / 60 + "분" : seconds + "초";
	}

	// error는 MiniSIEM.api가 거부한 값이다. retry를 주면 다시 시도 버튼을 붙인다.
	function errorBox(error, retry) {
		const $box = $("<div>").addClass("error-box").append(
			$("<strong>").text(error.title), $("<p>").text(error.message));
		if (retry) $box.append($("<button>").attr("type", "button").text("다시 시도").on("click", retry));
		if (error.requestId) $box.append($("<small>").text("요청 ID " + error.requestId));
		return $box;
	}

	function link(view, params) { return "#/" + view + "?" + new URLSearchParams(params); }

	// 폼의 값이 화면의 결과를 만든 조건과 다를 때 알린다. 결과는 가리지 않는다.
	// check()는 비교할 결과가 없으면 null을, 있으면 { ids: 값이 다른 입력란의 id들, before: 결과를 만든 조건을 적은 글 }을 돌려준다.
	// 돌려주는 $stale을 결과 요약 줄에 넣고, 조건이나 결과가 바뀔 때마다 draw를 부른다. 폼에 입력할 때는 스스로 부른다.
	function unapplied($form, check) {
		// 글자를 칠 때마다 읽히지 않게, 같음에서 다름으로 넘어갈 때만 여기에 넣는다.
		const $live = $("<p>").addClass("visually-hidden").attr("role", "status").appendTo($form);
		const $stale = $("<span>").addClass("stale state state-warning").text("바꾸기 전 조건의 결과").prop("hidden", true);
		let dirty = false;

		function draw() {
			const { ids, before } = check() || { ids: [] };
			$form.find("label").each(function () {
				const $label = $(this), $input = $label.find("textarea, select, input");
				const on = ids.includes($input.attr("id"));
				// 이름표 안에 있어 입력란의 이름으로 함께 읽힌다.
				if (on && !$label.hasClass("changed")) $input.before($("<span>").addClass("changed-mark").text("· 바뀜"));
				if (!on) $label.children(".changed-mark").remove();
				$label.toggleClass("changed", on);
			});
			const now = ids.length > 0;
			$stale.prop("hidden", !now).attr("title", now ? "바꾸기 전: " + before : null);
			if (now !== dirty) $live.text(now ? "바꾼 조건을 아직 적용하지 않았습니다." : "");
			dirty = now;
		}

		$form.on("input change", draw);
		return { $stale: $stale, draw: draw };
	}

	// 시간별 건수의 막대. 가리키거나 화살표 키로 옮기면 그 구간의 건수를 글자로 보여 준다.
	// $el을 화면에 넣고 draw(data, from, to)로 그린다. 다시 그려도 focus와 고른 구간이 남는다.
	// from과 to는 조회 범위다. 막대는 UTC의 눈금에 맞춰져 양 끝의 막대가 범위를 벗어나는데, 서버는 범위 안의 이벤트만 센다.
	// 그래서 글에는 실제로 센 구간을 쓰고, 일부만 든 막대는 빗금으로 그린다. 주지 않으면 막대 전체를 센 것으로 본다.
	// pick(from, to)을 주면 막대를 누르거나 Enter를 쳤을 때 그 구간의 시작과 끝을 밀리초로 넘긴다. hint는 안내 글의 끝에 붙인다.
	function histogram(pick, hint) {
		let buckets, width, idle, $slots, lo, hi;
		let index = -1;
		let touch = false;  // 마지막 누름이 터치였다.
		let tapped = false; // 터치에는 가리키기가 없어, 처음 누르면 건수를 보여 주고 다시 누르면 넘어간다.

		const $readout = $("<p>").addClass("histogram-readout");
		const $ticks = $("<div>").addClass("histogram-ticks").attr("aria-hidden", "true");
		// 빗금의 뜻. 위의 글에 넣으면 글이 길어져 줄이 바뀌고, 막대를 고를 때마다 막대가 위아래로 움직인다.
		const $legend = $("<p>").addClass("histogram-legend").append($("<i>").attr("aria-hidden", "true"), $("<span>").text("빗금은 조회 범위에 일부만 든 구간"));
		const $bars = $("<div>").addClass("histogram-bars").toggleClass("pickable", !!pick).attr({ role: "slider", tabindex: 0, "aria-valuemin": 0 });
		// 맨 위와 가운데의 값, 최고점의 세모. 막대를 누르는 것을 가로채지 않게 CSS가 pointer-events를 끈다.
		const $max = $("<span>"), $half = $("<span>"), $peak = $("<i>").addClass("histogram-peak").text("▼");
		const $plot = $("<div>").addClass("histogram-plot").append(
			$("<div>").addClass("histogram-level").attr("aria-hidden", "true").append($max),
			$("<div>").addClass("histogram-level half").attr("aria-hidden", "true").append($half), $bars, $peak.attr("aria-hidden", "true"));

		function start(i) { return new Date(buckets[i].start).getTime(); }
		// 막대가 실제로 센 구간
		function counted(i) {
			const from = Math.max(start(i), lo);
			return [from, Math.max(from, Math.min(start(i) + width, hi))];
		}
		function partial(i) { const [from, to] = counted(i); return to - from < width; }
		// "5시간 50분", "19분 54초". 내림하면 19분 54초가 "19분"이 되어 실제보다 짧게 읽히므로 남는 초도 적는다.
		function span(ms) {
			const seconds = Math.ceil(ms / 1000);
			return [[Math.floor(seconds / 3600), "시간"], [Math.floor(seconds / 60) % 60, "분"], [seconds % 60, "초"]]
				.filter(function ([n]) { return n; }).map(function ([n, unit]) { return n + unit; }).join(" ") || "0초";
		}
		function label(i) {
			const [from, to] = counted(i);
			// 올린 길이가 전체와 같으면("30분 중 30분") 길이는 빼고 부분 구간이라고만 적는다.
			return range(from, to) + " · " + count(buckets[i].count) + "건" + (!partial(i) ? "" : " · 부분 구간" +
				(Math.ceil((to - from) / 1000) * 1000 < width ? "(" + interval(width / 1000) + " 중 " + span(to - from) + ")" : ""));
		}
		// 눈금은 막대의 경계가 아니라 시각의 자리에 놓는다. 조회 범위를 7개 이하로 나누는 가장 짧은 간격이고 브라우저의 시각에 맞춘다.
		function ticks(from, to) {
			const S = 1000, M = 60 * S, H = 60 * M, D = 24 * H;
			const steps = [S, 5 * S, 10 * S, 30 * S, M, 5 * M, 10 * M, 30 * M, H, 2 * H, 4 * H, 6 * H, 12 * H, D, 2 * D, 5 * D, 10 * D];
			const step = steps.find(function (size) { return (to - from) / size <= 7; }) || 10 * D;
			const marks = [];
			const mark = function (at) {
				const [date, clock] = time(at).split(" "), day = date.slice(5), midnight = clock.startsWith("00:00:00");
				marks.push({ at: at, day: day, bold: step >= D || midnight,
					text: step >= D ? day : (midnight ? day + " " : "") + clock.slice(0, step < M ? 8 : 5) });
			};
			if (step >= D) {
				// 날짜 눈금은 그 날의 자정을 달력으로 만든다. 서머타임이 바뀌는 날은 24시간이 아니라 시간을 더해서는 자정에 닿지 않는다.
				// 자정이 없는 날(00:00에 시계를 앞당기는 시간대)은 그 날의 첫 시각 01:00이 된다. 그 시각이 다음 날로 넘어가지 않게 날마다 자정을 다시 맞춘다.
				const day = new Date(from);
				for (day.setHours(0, 0, 0, 0); day <= to; day.setDate(day.getDate() + 1), day.setHours(0, 0, 0, 0)) {
					// 며칠 간격이면 1970-01-01부터 센 날의 수로 맞춘다. 반올림이 서머타임의 한 시간을 없앤다.
					if (day >= from && Math.round((day - new Date(1970, 0, 1)) / D) % (step / D) === 0) mark(day.getTime());
				}
				return marks;
			}
			// ponytail: 시각 눈금은 범위의 끝에 맞춘다. 범위 안에서 서머타임이 바뀌면 그 앞이 간격의 배수에서 한 시간 어긋난 시각에 놓인다(글과 자리는 맞다).
			const offset = -new Date(to).getTimezoneOffset() * M;
			for (let at = Math.ceil((from + offset) / step) * step - offset; at <= to; at += step) mark(at);
			return marks;
		}
		// 글이 겹치면 하나씩 건너뛴다. 날짜가 든 눈금이 건너뛰어졌으면 남은 첫 눈금에 날짜를 붙인다.
		function thin() {
			let shown = $ticks.children().removeClass("skip").each(function () { this.textContent = this.dataset.text; }).get();
			const dated = shown.some(function (el) { return el.classList.contains("day"); });
			const clash = function () {
				return shown.some(function (el, i) { return i && shown[i - 1].getBoundingClientRect().right + 6 > el.getBoundingClientRect().left; });
			};
			while (shown.length > 1 && clash()) {
				shown.forEach(function (el, i) { el.classList.toggle("skip", i % 2 === 1); });
				shown = shown.filter(function (el, i) { return i % 2 === 0; });
			}
			if (dated && !shown.some(function (el) { return el.classList.contains("day"); })) shown[0].textContent = shown[0].dataset.day + " " + shown[0].dataset.text;
		}
		new ResizeObserver(thin).observe($ticks[0]);
		function slotAt(target) { return $slots.findIndex(function ($slot) { return $slot[0].contains(target); }); }

		function show(i) {
			if (index >= 0) $slots[index].removeClass("selected");
			index = i;
			$readout.text(i < 0 ? idle : label(i));
			if (i >= 0) $slots[i].addClass("selected");
		}
		function describe(i) {
			$bars.attr({ "aria-label": "시간별 이벤트 수, " + idle, "aria-valuemax": buckets.length - 1, "aria-valuenow": i, "aria-valuetext": label(i) });
		}
		function select(i) {
			show(i);
			if (i >= 0) describe(i);
		}
		function choose() { if (pick && index >= 0) pick(start(index), start(index) + width); }

		function draw(data, from, to) {
			const selected = index < 0 ? null : start(index);
			const max = Math.max(...data.buckets.map(function (b) { return b.count; }));
			const seconds = data.interval_seconds;
			buckets = data.buckets;
			width = seconds * 1000;
			const first = start(0), end = start(buckets.length - 1) + width;
			lo = from === undefined ? first : new Date(from).getTime();
			hi = to === undefined ? end : new Date(to).getTime();
			// 최대가 여러 막대면 가장 새 것이다.
			const peak = max > 0 ? buckets.findLastIndex(function (b) { return b.count === max; }) : -1;
			const parts = buckets.some(function (b, i) { return partial(i); });
			idle = "구간 " + interval(seconds) + " · 최대 " + count(max) + "건" +
				(peak < 0 ? "" : "(" + range(counted(peak)[0]).slice(5, seconds < 60 ? 19 : 16) + (partial(peak) ? " · 부분 구간" : "") + ")") +
				(hint ? " · " + hint : "");
			$legend.prop("hidden", !parts);
			$slots = buckets.map(function (b, i) {
				return $("<div>").toggleClass("part", partial(i)).append($("<div>").css("height", b.count ? Math.max(3, b.count / max * 100) + "%" : 0));
			});
			$bars.empty().append($slots);
			$max.text(count(max));
			$half.text(count(max / 2)).parent().prop("hidden", max < 2); // 선은 꼭 절반의 자리라 홀수면 "1.5"다.
			$peak.prop("hidden", peak < 0).css("left", (peak + 0.5) / buckets.length * 100 + "%");
			$ticks.empty().append(ticks(Math.max(lo, first), Math.min(hi, end)).map(function (mark) {
				return $("<span>").toggleClass("day", mark.bold).attr({ "data-text": mark.text, "data-day": mark.day }).text(mark.text)
					.css("left", (mark.at - first) / (end - first) * 100 + "%");
			}));
			thin();
			index = -1;
			// 고른 구간이 기간에서 밀려났으면 가장 가까운 첫 구간을 고른다.
			show(selected === null ? -1 : Math.max(0, buckets.findLastIndex(function (b, i) { return start(i) <= selected; })));
			// focus가 있을 때 고치면 화면 낭독기가 그릴 때마다 읽는다. 다음에 키로 옮길 때 고친다.
			if (document.activeElement !== $bars[0]) describe(Math.max(0, index));
		}

		$bars.on("mouseover", function (event) {
			const i = slotAt(event.target);
			if (i >= 0) select(i);
		}).on("mouseleave blur", function () { select(-1); })
			.on("focus", function () { if (index < 0) select(0); })
			.on("pointerdown", function (event) {
				touch = event.originalEvent.pointerType === "touch";
				tapped = touch && slotAt(event.target) !== index;
			})
			// 마우스로 두 번 누른 둘째는, 그사이 새로 그린 같은 자리의 막대에 닿았을 수 있어 받지 않는다.
			// 터치는 첫 누름이 건수 보기이고 둘째가 이동이며, 새로 그린 막대의 첫 누름은 다시 건수 보기다.
			.on("click", function (event) { if (!tapped && (touch || !(event.detail > 1))) choose(); })
			.on("keydown", function (event) {
				if (event.key === "Enter") choose();
				const next = { ArrowLeft: index - 1, ArrowDown: index - 1, ArrowRight: index + 1, ArrowUp: index + 1,
					Home: 0, End: buckets.length - 1 }[event.key];
				if (next === undefined) return;
				event.preventDefault();
				select(Math.min(Math.max(next, 0), buckets.length - 1));
			});
		return { $el: $("<section>").addClass("histogram").append($readout, $plot, $ticks, $legend), draw: draw };
	}

	// ---- JSON 원문 ----
	// 파싱하지 않고 토큰만 나눠, 수와 겹치는 키를 응답에 온 그대로 보여 준다. 입력은 유효한 JSON이어야 한다.
	const JSON_TOKEN = /"[^"\\]*(?:\\.[^"\\]*)*"|[{}[\],:]|[^\s{}[\],:"]+/g;

	function prettyJSON(text) {
		let out = "", depth = 0, previous = "";
		for (const [token] of text.matchAll(JSON_TOKEN)) {
			const opened = previous === "{" || previous === "[";
			const closes = token === "}" || token === "]";
			if (closes) depth--;
			if (closes ? !opened : opened || previous === ",") out += "\n" + "  ".repeat(depth);
			out += token === ":" ? ": " : token;
			if (token === "{" || token === "[") depth++;
			previous = token;
		}
		return out;
	}

	// 객체 원문을 [키, 값의 원문] 목록으로 나눈다.
	function jsonMembers(text) {
		const members = [];
		let depth = 0, key = null, start = 0;
		for (const match of text.matchAll(JSON_TOKEN)) {
			const token = match[0];
			if (depth === 1 && key === null && token[0] === '"') {
				key = JSON.parse(token);
			} else if (depth === 1 && token === ":") {
				start = match.index + 1;
			} else if (depth === 1 && key !== null && (token === "," || token === "}")) {
				members.push([key, text.slice(start, match.index).trim()]);
				key = null;
			}
			if (token === "{" || token === "[") depth++;
			else if (token === "}" || token === "]") depth--;
		}
		return members;
	}

	// 배열 원문을 값의 원문으로 나눈다.
	function jsonItems(text) {
		const items = [];
		let depth = 0, start = 0;
		for (const { 0: token, index } of text.matchAll(JSON_TOKEN)) {
			if (depth === 1 && (token === "," || token === "]")) {
				const item = text.slice(start, index).trim();
				if (item) items.push(item);
				start = index + 1;
			}
			if (token === "{" || token === "[") {
				if (depth++ === 0) start = index + 1;
			} else if (token === "}" || token === "]") depth--;
		}
		return items;
	}

	// ---- CSV ----

	// 표 계산 프로그램이 수식으로 읽는 값이다. 앞의 공백과 제어 문자는 버리고 읽을 수 있고, 전각 기호도 수식이 된다.
	const FORMULA = /^[\s\p{C}]*[=+\-@＝＋－＠]/u;

	// RFC 4180의 한 줄. 모든 값을 따옴표로 감싸고, 수식이 될 값은 앞에 작은따옴표를 붙여 글자로 읽게 한다.
	// 쉼표로 나눠 읽을 때만 막는다. 세미콜론이나 탭으로 나누면 "x;=1+1;y"의 가운데가 수식이 될 수 있다.
	function csvRow(values) {
		return values.map(function (value) {
			const text = String(value ?? "");
			return '"' + (FORMULA.test(text) ? "'" : "") + text.replace(/"/g, '""') + '"';
		}).join(",") + "\r\n";
	}

	// ---- 검색 조건 ----

	// attributes의 경로에 쓸 수 있는 이름만 받는다. 서버의 validPath와 같다.
	function searchable(field) {
		if (!field.startsWith("attributes.")) return FIELDS.includes(field);
		const parts = field.slice("attributes.".length).split(".");
		return !parts[0].startsWith("__special_subcolumn") && parts.length <= MAX_PATH_DEPTH &&
			parts.every(function (part) { return /^[\p{L}\p{Nd}\p{M}_@-]+$/u.test(part); });
	}

	function tooLong(query) { return new TextEncoder().encode(query).length > MAX_QUERY_BYTES; }

	// field가 정확히 value인 조건이다. 빈 값은 값이 없다는 조건이 된다. 만들 수 없으면 null이다.
	function condition(field, value) {
		if (!searchable(field)) return null;
		const text = String(value ?? "");
		const bare = /^[\w.:@-]+$/.test(text) && !/^(and|or|not)$/i.test(text);
		const result = field + "=" + (bare ? text : '"' + text.replace(/["\\]/g, "\\$&") + '"');
		return tooLong(result) ? null : result;
	}

	// 검색식을 조건 부분과 | 뒤의 명령으로 나눈다. 따옴표 안의 공백, 괄호, |는 값이다. terms에는 괄호와 AND, OR, NOT도 하나씩 들어간다.
	function splitQuery(query) {
		const terms = [];
		for (const match of query.matchAll(/[|()]|(?:"[^"\\]*(?:\\[\s\S][^"\\]*)*"|[^\s"|()])+/g)) {
			if (match[0] === "|") return { terms: terms, filter: query.slice(0, match.index).trimEnd(), commands: query.slice(match.index) };
			terms.push(match[0]);
		}
		return { terms: terms, filter: query.trimEnd(), commands: "" };
	}

	// 조건을 명령 앞에 더한다. 괄호 밖에 OR가 있으면 지금 식을 괄호로 묶어, 더한 조건이 식 전체에 걸리게 한다.
	// 모든 결과에 이미 걸린 조건이면 그대로 두고, 검색식의 한도를 넘으면 null이다.
	function addCondition(query, extra) {
		const { terms, filter, commands } = splitQuery(query);
		let depth = 0, deepest = 0, either = false, present = false;
		terms.forEach(function (term, i) {
			if (term === "(") deepest = Math.max(deepest, ++depth);
			else if (term === ")") depth--;
			else if (depth > 0) return;
			else if (/^or$/i.test(term)) either = true;
			else if (term === extra && !/^not$/i.test(terms[i - 1])) present = true;
		});
		if (present && !either) return query;
		if (either && deepest >= MAX_DEPTH) return null;
		const result = [either ? "(" + filter.trim() + ")" : filter, extra, commands].filter(Boolean).join(" ");
		return tooLong(result) ? null : result;
	}

	// 검색식 오류의 자리를 표시한 검색식. position은 1부터 세는 문자 수이고 식의 끝을 가리킬 수도 있다.
	// start와 end는 입력란에서 그 글자를 고를 때 쓴다.
	function markQuery(query, position) {
		const chars = Array.from(query);
		const before = chars.slice(0, position - 1).join("");
		const at = chars[position - 1] || "";
		const $el = $("<pre>").append(document.createTextNode(before), $("<mark>").text(at.trim() ? at : at + "\u00a0"),
			document.createTextNode(chars.slice(position).join("")));
		return { $el: $el, start: before.length, end: before.length + at.length };
	}

	// 값 대신 해시가 든 group_key다. 조건이 아니라 검색할 수 없다.
	function hashedGroup(key) { return /^\S+ sha256:[0-9a-f]{64}$/.test(key); }

	// 규칙의 검색식에 탐지한 그룹(group_key)을 더한다. 검색식의 한도를 넘거나 검색할 수 없는 그룹이면 null이다.
	function groupQuery(query, key) {
		if (key === "") return query;
		const conditions = splitQuery(query).terms.filter(function (term) { return !/^([()]|and|or|not)$/i.test(term); });
		if (hashedGroup(key) || conditions.length >= MAX_CONDITIONS) return null;
		return addCondition(query, key);
	}

	// 목록 옆에 두는 상세(dialog). 1280px 이상이면 모달이 아니게 열고, 좁으면 모달로 연다.
	// options: list(목록. 그 안과 상세 안에서 Esc를 듣는다), near(Esc를 듣는 곳의 선택자), close(닫는 함수), closer(닫기 버튼),
	// keep(바꾸는 동안 보던 줄의 자리를 지키는 함수), anchor(상세 안에서 자리의 기준이 되는 요소를 돌려주는 함수).
	// 돌려주는 show는 폭에 맞게 열고, stop은 화면을 떠날 때 부른다.
	function side(dialog, options) {
		const wide = matchMedia("(min-width: 1280px)");
		function show() {
			if (wide.matches) dialog.show(); else dialog.showModal();
		}
		// 폭이 경계를 넘으면 같은 내용을 다른 방식으로 다시 연다. 다시 읽지 않는다.
		// 늦게 오는 close 이벤트는 다시 열린 것을 보고 아무것도 하지 않는다.
		function reopen() {
			if (!dialog.open) return;
			// 나중에 연 모달이 맨 위에 놓인다. 로그인 창이나 확인 창이 떠 있을 때 다시 열면 상세가 그 창을 덮어,
			// 로그인하지 않은 사람에게 앞의 내용이 보이고 그 창을 쓸 수 없다. 그때는 닫는다.
			if (Array.from(document.querySelectorAll("dialog:modal")).some(function (other) { return other !== dialog; })) return options.close();
			// 폭에 따라 안내 줄이 생기거나 없어져 같은 scrollTop이 같은 자리가 아니다. 기준 요소가 있던 자리를 지킨다.
			const anchor = options.anchor();
			const place = function () { return anchor ? anchor.getBoundingClientRect().top - dialog.getBoundingClientRect().top : -dialog.scrollTop; };
			const active = document.activeElement, top = place(), start = dialog.scrollTop === 0;
			options.keep(function () { dialog.close(); show(); });
			// 모달 밖에는 focus가 남을 수 없다. 목록에 있던 focus는 닫기로 옮긴다.
			const to = dialog.contains(active) || wide.matches ? active : options.closer;
			if (to === document.body) document.activeElement.blur(); else to.focus({ preventScroll: true });
			dialog.scrollTop = start ? 0 : dialog.scrollTop + place() - top; // 맨 위에 있었으면 새로 생긴 안내 줄이 가리지 않게 맨 위에 둔다.
		}
		wide.addEventListener("change", reopen);
		// 모달이 아니면 Esc가 저절로 듣지 않는다. 상세와 목록 안에서만 듣는다. 마우스로 연 뒤에는 focus가 목록에 남는다.
		$(dialog).add(options.list).on("keydown", function (event) {
			if (event.key === "Escape" && dialog.open && !dialog.matches(":modal") && event.target.closest(options.near)) options.close();
		});
		return { show: show, stop: function () { wide.removeEventListener("change", reopen); } };
	}

	MiniSIEM.format = {
		side,
		time, utcOffset, range, readAt, count, clip, duration, interval, severity, alertStatus, alertState, valueText, errorBox, link, unapplied, histogram,
		prettyJSON, jsonMembers, jsonItems, csvRow, searchable, condition, splitQuery, addCondition, markQuery, hashedGroup, groupQuery,
	};
})();
