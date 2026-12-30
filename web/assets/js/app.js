// 탐색과 상단 표시를 맡는다. 화면은 MiniSIEM.views에 이름으로 등록한다.
//   open($root)     화면에 들어올 때 한 번. DOM을 만든다.
//   update(params)  들어온 직후와 주소가 바뀔 때마다. params는 주소의 URLSearchParams다.
//   close()         떠날 때. 진행 중인 요청을 취소한다. DOM은 여기서 비운다.
// 요약을 보여 주는 화면은 아래 둘도 갖는다. 상단과 화면이 요청 하나를 함께 쓴다.
//   span()          요약할 최근 구간의 길이(ms). update 뒤에 읽는다.
//   show(summary)   요약을 읽을 때마다. summary는 아래 merge의 결과다.
//   wait(at)        오래된 값을 다시 읽기 시작할 때. at은 보이는 값의 시각이다.
(function () {
	const { views, api, format } = MiniSIEM;

	// 요청 하나가 검색의 동시 실행 자리 하나를 쓴다.
	const REFRESH_MS = 30 * 1000;
	const OLD_MS = 3 * REFRESH_MS; // 절전이나 탭 숨김으로 갱신이 멈췄던 값이다. 느린 응답은 여기에 들지 않는다.
	const HEADER_SPAN = 15 * 60 * 1000;
	// 기본 탐지 규칙이 보는 구간과 같다. 이보다 오래 수집이 없으면 탐지할 이벤트도 없다.
	const INGEST_LIMIT = 5 * 60 * 1000;

	let active = null; // 지금 화면의 이름
	let routed;        // 화면에 마지막으로 넘긴 주소
	let checking = null; // 진행 중인 health 요청
	let loading = null; // 진행 중인 요약 요청의 AbortController
	let timer;
	let span = 0; // 지금 화면이 요약하는 구간. 요약을 쓰지 않는 화면이면 0이다.
	let shown = {}, header = {}; // 화면과 상단이 보여 주는 요약
	let known; // 마지막으로 읽은 수집 상태. 바뀔 때만 알리려고 기억한다. 사용자가 바뀌면 페이지를 새로 읽어 사라진다.

	function checkHealth() {
		checking = checking || readHealth().finally(function () { checking = null; });
		return checking;
	}

	function readHealth() {
		// 같은 글자를 다시 넣어도 화면 낭독기가 읽을 수 있어 바뀔 때만 넣는다. 정상이 아니면 모두 주의다.
		const $status = $("#health-status");
		const show = function (text) {
			$status.attr("class", "state state-" + (text === "정상" ? "ok" : "warning"));
			if ($status.text() !== text) $status.text(text);
		};
		return api.health().then(function () {
			show("정상");
		}, function (error) {
			// 503이면 API는 응답했고 일부 DB가 준비되지 않은 상태다.
			const components = error.body.components;
			if (!components) {
				show(error.status === 0 ? "API 응답 없음" : "상태 확인 실패");
				return;
			}
			const down = Object.keys(components).filter(function (name) {
				return components[name] !== "ok";
			});
			show("DB 준비 안 됨: " + down.join(", "));
		});
	}

	// ---- 요약 ----

	// 새로 읽은 요약을 앞의 요약에 합친다. 이벤트와 Alert는 따로 실패하며, 실패한 쪽은 앞의 값과 그 시각을 남긴다.
	//   { events: { data, at, from, to, error }, alerts: { data, at, error }, error }
	// data가 없으면 아직 한 번도 읽지 못한 것이다. error는 요청 전체가 실패했을 때만 있다.
	function merge(previous, { data, at, error }) {
		const part = function (name, range) {
			const failed = error || data[name].error;
			return failed ? { ...previous[name], error: failed } : { data: data[name], at: at, ...range };
		};
		return { events: part("events", data && { from: data.from, to: data.to }), alerts: part("alerts"), error: error };
	}

	// 넓은 구간이 무거워 실패한 것이다. 수집 상태는 짧은 구간으로 읽을 수 있다.
	function tooHeavy({ data }) {
		const error = data && data.events.error;
		return !!error && (error.code === "search_timeout" || error.code === "search_memory_limit");
	}

	// 오래된 값을 지금의 상태로 보이지 않게 한다. 갱신에 실패한 값은 이미 언제의 값인지 적혀 있다.
	function hideOld() {
		const old = function (part) { return part && part.data && !part.error && api.now() - part.at > OLD_MS; };
		if (old(header.events)) {
			showIngest("unknown", "확인 중");
			showBand();
		}
		if (old(header.alerts)) $("#open-alerts").text("열린 Alert 확인 중");
		if (span && old(shown.events)) views[active].wait(shown.events.at);
	}

	async function refresh() {
		if (document.hidden) return;
		hideOld();
		if (loading) return;
		clearInterval(timer); // 간격은 마지막 요청부터 잰다.
		timer = setInterval(refresh, REFRESH_MS);
		const { signal } = loading = new AbortController();
		const read = function (ms) { return api.summary(ms, signal).catch(function (error) { return { error: error }; }); };
		try {
			let result = await read(span || HEADER_SPAN);
			if (signal.aborted) return;
			if (span) {
				shown = merge(shown, result);
				views[active].show(shown);
				if (tooHeavy(result)) result = await read(HEADER_SPAN);
				if (signal.aborted) return;
			}
			header = merge(header, result);
			showHeader();
		} finally {
			if (!signal.aborted) loading = null;
		}
	}

	function pollHealth() {
		if (!document.hidden) checkHealth();
	}

	// 진행 중인 요청을 취소하고 바로 다시 읽는다.
	function reload() {
		if (loading) loading.abort();
		loading = null;
		refresh();
	}

	function showIngest(state, text) { $("#ingest-status").attr("class", "state state-" + state).text(text); }

	// 수집 상태다. 상단, Overview, 규칙을 평가한 결과가 함께 쓴다. part를 주지 않으면 상단이 마지막으로 읽은 값이다.
	//   state   "ok", "stalled", "empty"(저장된 이벤트가 없다), "unknown"(한 번도 읽지 못했다)
	//   age     마지막 이벤트가 들어온 뒤 지난 시간(ms). at은 그 값을 읽은 시각이고, failed면 그 뒤의 갱신에 실패했다.
	MiniSIEM.ingest = function (part = header.events) {
		if (!part || !part.data) return { state: "unknown" };
		const last = part.data.last_ingested_at;
		// 둘 다 서버의 시각이라 브라우저의 시계와 관계없다. Date 헤더는 초 단위라 조금 이를 수 있다.
		const age = Math.max(0, part.at - new Date(last));
		// old면 읽은 지 오래된 값이다. 절전이나 탭 숨김으로 갱신이 멈췄다가 새 값을 기다리는 중이거나, 갱신에 계속 실패하고 있다.
		return { state: last === null ? "empty" : age <= INGEST_LIMIT ? "ok" : "stalled", age: age, at: part.at,
			failed: !!part.error, old: api.now() - part.at > OLD_MS };
	};

	// 띠는 되던 수집이 멈췄을 때만 보인다. 갱신하지 못했거나 오래된 값이어도 마지막으로 읽은 값이 멈춤이면 내리지 않고 언제의 값인지 적는다.
	function showBand() {
		const { state, age, at, failed, old } = MiniSIEM.ingest();
		const stalled = state === "stalled";
		$("#ingest-band").prop("hidden", !stalled);
		$("#ingest-band-text").text(!stalled ? "" : "마지막 이벤트가 " + format.duration(age) + " 전에 들어왔습니다(기준 " + format.duration(INGEST_LIMIT) +
			"). 최근 구간의 건수와 탐지 결과가 실제보다 적을 수 있습니다." +
			(failed || old ? (failed ? " 갱신 못 함 · " : " 다시 확인하는 중 · ") + format.range(at) + "에 확인한 값" : ""));
	}

	function showHeader() {
		const { alerts } = header;
		const ingest = MiniSIEM.ingest();
		const stalled = ingest.state === "stalled";
		const limit = "기준 " + format.duration(INGEST_LIMIT);
		let state = "unknown", text = "확인 못 함";
		if (ingest.state !== "unknown") {
			state = ingest.state === "ok" ? "ok" : "warning";
			// 멈춘 동안에는 띠가 마지막 이벤트의 때를 말한다.
			text = ingest.state === "empty" ? "저장된 이벤트 없음" : stalled ? "멈춤" : "정상 · 마지막 " + format.duration(ingest.age) + " 전 (" + limit + ")";
			if (ingest.failed && stalled) text += " · 갱신 못 함";
			else if (ingest.failed) {
				state = "unknown";
				text = "갱신 못 함 · " + format.range(ingest.at) + "에 " + text;
			}
		}
		showIngest(state, text);
		showBand();
		// 읽은 값이 정상과 멈춤 사이에서 바뀔 때만 알린다. 처음 읽은 값과 읽지 못한 것은 바뀐 것이 아니다.
		if (ingest.state !== "unknown" && !ingest.failed) {
			$("#ingest-change").text(known === "ok" && stalled ? "수집이 멈췄습니다." : known === "stalled" && ingest.state === "ok" ? "수집이 다시 정상입니다." : "");
			known = ingest.state;
		}

		text = alerts.data ? format.count(alerts.data.open) + "건" : "확인 못 함";
		if (alerts.data && alerts.error) text += " (갱신 못 함 · " + format.range(alerts.at) + "의 값)";
		$("#open-alerts").text("열린 Alert " + text);
	}

	// 화면이 지금 보여 주는 기간을 상단에 표시한다. 화면을 바꾸면 지워진다.
	MiniSIEM.showRange = function (from, to) {
		const start = format.utcOffset(from), end = format.utcOffset(to);
		const zone = start && end && start !== end ? "시작 " + start + ", 끝 " + end : end || start;
		$("#time-range").text(format.range(from, to) + (zone && " (" + zone + ")"));
	};

	// 떠난 화면에서 보낸 요청의 실패를 알린다. 화면을 옮겨도 닫을 때까지 남는다.
	MiniSIEM.report = function ($box) {
		$("#app-reports").append($box.attr("role", "alert").append(" ", $("<button>").attr("type", "button").text("알림 닫기").on("click", function () {
			$box.remove();
			$("#app-reports").trigger("focus");
		})));
	};

	// 화면이나 조건을 바꾼다. 같은 주소로 가면 다시 조회한다.
	MiniSIEM.go = function (view, params) {
		const next = format.link(view, params);
		if (location.hash === next) route();
		else location.hash = next;
	};

	// again은 같은 사용자가 다시 로그인해, 보던 주소를 그대로 다시 읽는 것이다.
	function route(again) {
		if (MiniSIEM.login.asking()) return; // 화면이 여는 dialog가 로그인을 덮는다. 로그인하면 그때의 주소로 다시 부른다.
		const [, name, query] = location.hash.match(/^#\/(\w+)(?:\?(.*))?$/s) || [];
		const $links = $("#app-nav a");
		const $link = $links.filter(function () { return this.hash === "#/" + name; });
		if (!$link.length) {
			location.replace("#/overview");
			return;
		}
		const view = views[name];
		if (name !== active) {
			if (views[active]) views[active].close();
			active = name;
			shown = {};
			$links.removeAttr("aria-current");
			$link.attr("aria-current", "page");
			$("#time-range").empty();
			document.title = $link.text() + " - MiniSIEM";
			const $root = $("#app-root").empty();
			if (view) view.open($root);
			else $root.append($("<p>").text($link.text() + " 화면은 준비 중입니다."));
		}
		// update는 조건의 폼을 주소의 값으로 채운다. 다시 로그인한 것이면 적용하지 않고 넣어 둔 값을 되돌려 놓는다.
		// 화면이 "주소의 값"으로 기억하는 것은 그대로라, 되돌린 값은 사용자가 방금 고친 것과 같이 다뤄진다.
		const typed = again === true ? $("#search-form, #alerts-form").find("textarea, select, input").map(function () { return { input: this, value: this.value }; }).get() : [];
		if (view) view.update(new URLSearchParams(query));
		for (const { input, value } of typed) {
			// 상대 기간일 때 감춰져 있는 시작과 끝은 넣어 둔 값이 아니다. 방금 다시 조회한 구간을 둔다. 기간은 앞에서 먼저 되돌렸다.
			if (input.closest(".search-custom, .alerts-custom") && $(input.form).find("[id$=-range]").val() !== "custom") continue;
			if (input.value === value) continue;
			input.value = value;
			$(input).trigger("input").trigger("change"); // 직접 지정의 입력란을 보이고, 적용하지 않은 조건의 표시를 다시 정한다.
		}
		routed = location.hash;

		const before = span;
		span = view && view.span ? view.span() : 0;
		delete shown.events; // 다른 구간의 값이다.
		// 화면이 기다리던 요청을 취소하면 상단이 쓸 요청을 다시 보낸다.
		if (span || (before && loading)) reload();
		else if (!timer) refresh();
	}

	MiniSIEM.checkHealth = checkHealth;
	MiniSIEM.refresh = reload;

	$(function () {
		// 고정된 머리글은 문구에 따라 높이가 바뀐다. 그 아래에 붙는 것과 scroll-padding-top이 이 값을 쓴다.
		const header = $(".app-header")[0];
		new ResizeObserver(function () { document.documentElement.style.setProperty("--header", header.offsetHeight + "px"); }).observe(header);
		// 글을 쓰는 칸은 focus가 와도 브라우저가 쓰는 자리만 보이게 하고 칸의 윗변은 맞추지 않는다. 고정된 머리글 뒤에 걸쳐 있으면 꺼낸다.
		// 다른 창에 다녀와 focus가 다시 온 것(relatedTarget 없음)은 옮기지 않는다. 읽던 자리를 잃는다. 상세(dialog)는 그 안에서 스크롤한다.
		// 키보드로 온 focus만이다. 누르는 도중에 문서를 옮기면 떼는 자리가 다른 줄이 되어 글이 엉뚱한 줄에 들어가고 끌어 고르기가 끊긴다.
		// 글을 쓰는 칸은 마우스로 눌러도 :focus-visible이라, 마지막 입력이 누르기였는지를 따로 적어 둔다.
		let pointed = false;
		document.addEventListener("pointerdown", function () { pointed = true; }, true);
		document.addEventListener("keydown", function () { pointed = false; }, true);
		$(document).on("focusin", "#app-root textarea, #app-root input", function (event) {
			const hidden = header.getBoundingClientRect().bottom + 8 - this.getBoundingClientRect().top;
			if (!pointed && event.relatedTarget && hidden > 0 && getComputedStyle(header).position === "sticky" && !this.closest("dialog")) scrollBy({ top: -hidden, behavior: "instant" });
		});
		checkHealth();
		$(document).on("visibilitychange", pollHealth);
		setInterval(pollHealth, REFRESH_MS); // 요약의 주기는 화면을 옮길 때마다 다시 재므로 따로 둔다.
		let entered = false;
		MiniSIEM.login.start(function () {
			// 묻는 동안 주소가 바뀌었으면(뒤로 가기) 폼은 새 주소의 값이어야 한다.
			route(entered && location.hash === routed);
			if (entered) return reload(); // 다시 로그인했다. 상단도 바로 고친다.
			entered = true;
			$(window).on("hashchange", route);
			$(document).on("visibilitychange", refresh);
		});
	});
})();
