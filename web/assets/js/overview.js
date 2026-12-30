// Overview 화면. 구간(range)은 주소에 둔다. 요약은 app.js가 읽어 주고 여기서는 그리기만 한다.
(function () {
	const { format } = MiniSIEM;

	const HOUR = 3600 * 1000;
	const SPANS = { "1h": HOUR, "4h": 4 * HOUR, "24h": 24 * HOUR, "7d": 7 * 24 * HOUR, "30d": 30 * 24 * HOUR };
	const DEFAULT_RANGE = "24h";
	const TOP_FIELDS = ["severity", "source_type", "src_ip", "username"];

	// 고정된 틀이다. 값은 넣지 않고, 아래에서 모두 텍스트로 채운다.
	const TEMPLATE = `
		<div class="overview-bar">
			<label>구간
				<select id="overview-range">
					<option value="1h">최근 1시간</option>
					<option value="4h">최근 4시간</option>
					<option value="24h">최근 24시간</option>
					<option value="7d">최근 7일</option>
					<option value="30d">최근 30일</option>
				</select>
			</label>
			<p id="overview-status" tabindex="-1">불러오는 중…</p>
		</div>
		<div id="overview-error" class="problem" role="alert"></div>
		<section id="overview-alerts" aria-labelledby="overview-alerts-title">
			<h2 id="overview-alerts-title">Alert <small>고른 구간과 관계없이 지금의 값</small></h2>
			<div class="problem" role="alert"></div>
			<p class="note"></p>
			<div class="overview-body" hidden>
				<ul class="figures"></ul>
				<!-- 열린 Alert의 수에는 조사 중인 것이 들지 않는다. 조사 중인 Alert에 그룹이 더해진 것을 알 자리는 여기뿐이다. 0건이면 줄이 없다. -->
				<p class="new-groups" hidden><a><b></b> <small>확인한 뒤에 더해진 그룹</small></a></p>
				<h3>최근 Alert (만든 시각)</h3>
				<ul class="recent-alerts"></ul>
				<p class="empty">만들어진 Alert가 없습니다.</p>
			</div>
		</section>
		<section id="overview-events" aria-labelledby="overview-events-title">
			<h2 id="overview-events-title">이벤트 <small>고른 구간의 값</small></h2>
			<div class="problem" role="alert"></div>
			<p class="note"></p>
			<div class="overview-body" hidden>
				<ul class="figures"></ul>
				<p class="empty"></p>
				<div class="overview-detail">
					<div class="overview-top"></div>
				</div>
			</div>
		</section>`;

	let $alerts, $events, $status, chart;
	let span;
	let shownEvents; // 막대를 눌렀을 때 쓰는, 화면에 있는 이벤트 요약

	function open($root) {
		$root.html(TEMPLATE);
		$alerts = $("#overview-alerts");
		$events = $("#overview-events");
		$status = $("#overview-status");
		chart = format.histogram(function (from, to) {
			// 첫 구간은 요약의 시작보다 앞설 수 있지만 그 앞의 이벤트는 세지 않았다.
			MiniSIEM.go("search", { q: "", from: iso(Math.max(from, new Date(shownEvents.from))), to: iso(Math.min(to, new Date(shownEvents.to))) });
		}, "막대를 누르거나 Enter로 검색");
		$events.find(".overview-detail").prepend(chart.$el);
		$events.find(".overview-top").append(TOP_FIELDS.map(function (name) {
			return $("<section>").append($("<h3>").text(name), $("<ul>").attr("data-field", name));
		}));
		$("#overview-range").on("change", function () { MiniSIEM.go("overview", { range: this.value }); });
	}

	function update(params) {
		const range = Object.hasOwn(SPANS, params.get("range")) ? params.get("range") : DEFAULT_RANGE;
		span = SPANS[range];
		$("#overview-range").val(range);
		$status.text("불러오는 중…");
		// 목록에 선택한 글자가 남아 있으면 fill이 이전 구간의 값을 그대로 둔다.
		if (selectedIn($events[0])) getSelection().removeAllRanges();
		// 다른 구간의 값이므로 새 값이 올 때까지 흐리게 두고 누를 수 없게 한다.
		$events.attr("aria-busy", "true").prop("inert", true);
	}

	function wait(at) { $status.text("다시 읽는 중… 아래는 " + format.range(at) + "의 값입니다."); }

	function show(summary) {
		const place = readingPlace();
		const top = place && place.getBoundingClientRect().top;
		draw(summary);
		if (place && place.getClientRects().length) window.scrollBy({ top: place.getBoundingClientRect().top - top, behavior: "instant" });
	}

	// 위쪽의 줄 수가 바뀌어도 제자리에 있어야 하는 요소다. focus가 화면에 있으면 그것이고, 아니면 스크롤한 화면의 첫 제목이다.
	// 브라우저의 스크롤 고정은 새로 만든 줄을 기준으로 잡으면 따라가지 못해 CSS에서 껐다.
	function readingPlace() {
		const visible = function (el) {
			const { top, bottom } = el.getBoundingClientRect();
			return bottom > 0 && top < innerHeight;
		};
		const focused = document.activeElement;
		if (focused.closest("#app-root") && visible(focused)) return focused;
		return scrollY > 0 ? $("#app-root").find("h2, h3, .histogram").get().find(visible) : null;
	}

	function draw({ events, alerts, error }) {
		$events.removeAttr("aria-busy").prop("inert", false);
		$status.text(!events.error && !alerts.error ? format.range(events.at) + " 기준 · 30초마다 갱신" :
			(events.error && alerts.error ? "" : "일부를 ") + "갱신하지 못했습니다. 30초마다 다시 읽습니다.");
		showProblem($("#overview-error"), error);
		showPart($alerts, alerts, error, "Alert를 읽지 못함", drawAlerts);
		showPart($events, events, error, "이벤트를 읽지 못함", drawEvents);
		if (events.data) MiniSIEM.showRange(events.from, events.to);
		else $("#time-range").empty();
	}

	function close() {} // 요약 요청은 app.js가 취소한다.

	// ---- 실패 ----

	function showPart($section, part, failed, title, drawPart) {
		showProblem($section.children(".problem"), failed || !part.error ? null : { title: title, ...part.error });
		$section.children(".note").text(!part.error ? "" :
			part.data ? "갱신하지 못해 " + format.range(part.at) + "의 값을 보여 줍니다." : "아직 읽지 못해 보여 줄 값이 없습니다.")
			.prop("hidden", !part.error);
		$section.children(".overview-body").prop("hidden", !part.data);
		if (part.data) drawPart(part);
	}

	// 같은 오류가 이어지면 그대로 둔다. 다시 넣으면 화면 낭독기가 30초마다 읽고 버튼의 focus가 사라진다.
	function showProblem($box, error) {
		const key = error ? error.title + "\n" + error.message : "";
		if ($box.data("key") === key) return;
		const focused = $box[0].contains(document.activeElement);
		$box.data("key", key).empty();
		if (error) $box.append(format.errorBox(error, retry));
		if (focused) $status[0].focus({ preventScroll: true });
	}

	function retry() {
		$status.text("다시 읽는 중…");
		MiniSIEM.refresh();
	}

	// ---- 목록 ----

	// 줄은 data-key로 구분하고, 줄마다 누를 수 있는 것은 많아야 하나다.
	// focus가 있는 줄은 옮기거나 새로 만들지 않고 그 자리에서 고친다. DOM에서 빠지면 focus를 잃는다.
	// 선택한 글자가 있는 목록은 선택을 푼 다음의 갱신에서 바꾼다. 그동안 값과 링크는 앞의 구간 그대로다.
	function fill(list, rows) {
		if (selectedIn(list)) return;
		if (list.children.length === rows.length && rows.every(function (row, i) { return row.isEqualNode(list.children[i]); })) return;
		const old = Array.from(list.children).find(function (row) { return row.contains(document.activeElement); });
		if (!old) return list.replaceChildren(...rows);
		const link = document.activeElement;
		const i = rows.findIndex(function (row) { return row.dataset.key === old.dataset.key; });
		if (i < 0) {
			// 목록에서 빠진 줄은 focus가 떠난 다음에 지운다.
			surround(old, [link, $("<span>").addClass("number").text("목록에서 빠짐")[0]], link, 0);
			return surround(list, [...rows, old], old, rows.length);
		}
		const next = rows[i].querySelector("a");
		link.setAttribute("href", next.getAttribute("href"));
		const cells = Array.from(rows[i].children);
		surround(old, cells, link, cells.indexOf(next));
		link.replaceChildren(...next.childNodes);
		surround(list, rows, old, i);
	}

	function selectedIn(el) {
		const selection = getSelection();
		return !selection.isCollapsed && selection.containsNode(el, true);
	}

	// parent의 자식을 children으로 바꾸되 i번째 자리에는 이미 있는 kept를 움직이지 않고 둔다.
	function surround(parent, children, kept, i) {
		for (const child of Array.from(parent.children)) if (child !== kept) child.remove();
		kept.before(...children.slice(0, i));
		kept.after(...children.slice(i + 1));
	}

	const STALLED = "수집이 멈춰 실제보다 적을 수 있습니다";

	function row(key, ...cells) { return $("<li>").attr("data-key", key).append(cells)[0]; }

	function figure(key, href, $label, count) {
		return row(key, $("<a>").attr("href", href).append($label, " ", $("<b>").text(format.count(count) + "건")));
	}

	// ---- Alert ----

	function drawAlerts({ data }) {
		const counts = new Map(data.severity.map(function (item) { return [item.value, item.count]; }));
		fill($alerts.find(".figures")[0], [
			figure("open", format.link("alerts", { status: "open" }), $("<span>").text("열린 Alert"), data.open),
			...[5, 4, 3, 2, 1].map(function (severity) {
				const count = counts.get(severity) || 0;
				return figure(severity, format.link("alerts", { status: "open", severity: severity }), format.severity(severity).toggleClass("zero", !count), count);
			})]);
		// 수가 바뀌면 글만 바꾼다. 줄을 새로 만들면 그 위의 focus를 잃는다. 서버가 이 값을 주지 않으면(앞 버전) 줄이 없다.
		const fresh = data.investigating_new_groups || 0, said = "＋ 조사 중인 Alert " + format.count(fresh) + "건에 새 그룹이 있습니다";
		const $fresh = $alerts.find(".new-groups").prop("hidden", !fresh);
		$fresh.children("a").attr("href", format.link("alerts", { status: "investigating" }));
		if (fresh && $fresh.find("b").text() !== said) $fresh.find("b").text(said);
		fill($alerts.find(".recent-alerts")[0], data.recent.map(function (alert) {
			return row(alert.id,
				$("<span>").addClass("recent-time").text(format.range(new Date(alert.created_at).setMilliseconds(0))),
				format.severity(alert.severity),
				$("<a>").attr("href", format.link("alerts", { id: alert.id })).text(format.clip(alert.title)),
				format.alertState(alert.status),
				// 묶음 Alert의 event_count는 그룹별 건수의 합이라 Alerts처럼 그룹 수를 적는다.
				$("<span>").addClass("number").text(alert.group_count ? "그룹 " + format.count(alert.group_count) + "개" : "이벤트 " + format.count(alert.event_count) + "건"));
		}));
		$alerts.find(".empty").prop("hidden", data.recent.length > 0);
	}

	// ---- 이벤트 ----

	function present(item) { return item.value !== null && item.value !== ""; }

	function iso(at) { return new Date(at).toISOString(); }

	function drawEvents(events) {
		const { data, from, to } = events;
		shownEvents = events;
		fill($events.find(".figures")[0], [
			figure("recent", format.link("search", { q: "", from: data.last_15m_from, to: data.last_15m_to }), $("<span>").text("최근 15분").append(
				MiniSIEM.ingest(events).state === "stalled" ? [" ", $("<span>").addClass("state state-warning").attr({ role: "img", title: STALLED, "aria-label": STALLED })] : null), data.last_15m),
			figure("total", format.link("search", { q: "", from: from, to: to }), $("<span>").text("구간 전체"), data.total)]);

		const $detail = $events.find(".overview-detail");
		$events.find(".empty").prop("hidden", data.total > 0).text(data.last_ingested_at === null ?
			"저장된 이벤트가 없습니다. 이벤트를 수집하면 여기에 나타납니다." : "이 구간에 발생한 이벤트가 없습니다. 구간을 넓혀 보세요.");
		// 0건이 되어도 focus가 있으면 숨기지 않는다.
		$detail.prop("hidden", data.total === 0 && !$detail[0].contains(document.activeElement));

		chart.draw(data.histogram, from, to);
		$events.find("[data-field]").each(function () {
			const name = this.dataset.field;
			// 심각도는 건수가 아니라 높은 순서로 읽는다.
			// 값이 없는 이벤트는 대개 가장 많아 다른 값의 막대를 모두 짧게 만든다. 건수만 쓰고 맨 아래에 둔다.
			const items = (name === "severity" ? data[name].toSorted(function (a, b) { return b.value - a.value; }) : data[name])
				.toSorted(function (a, b) { return present(b) - present(a); });
			const max = Math.max(...items.map(function (item) { return present(item) ? item.count : 0; }));
			fill(this, items.map(function (item) {
				const query = format.condition(name, item.value);
				const $value = query === null ? $("<span>").attr("title", "검색 조건으로 만들 수 없는 값") :
					$("<a>").attr({ href: format.link("search", { q: query, from: from, to: to }), title: "이 구간에서 검색" });
				const li = row(JSON.stringify(item.value), $value.addClass("value").append(format.valueText(name, item.value)),
					$("<span>").addClass("number").text(format.count(item.count)),
					present(item) ? $("<div>").addClass("share").css("width", item.count / max * 100 + "%") : null);
				li.classList.toggle("absent", !present(item));
				return li;
			}));
		});
	}

	MiniSIEM.views.overview = { open: open, update: update, close: close, span: function () { return span; }, show: show, wait: wait };
})();
