// Rules 화면. 주소에 id가 없으면 목록, 있으면 그 규칙의 편집, id=new면 새 규칙이다. 두 화면은 주소가 바뀌거나 새로 고칠 때만 읽는다.
(function () {
	const { api, format } = MiniSIEM;

	const NEW = "new";
	const SLACK_SECONDS = 30; // 서버가 실행 간격에 더하는 여유. internal/detection의 scheduleSlack과 같다.
	const SAVING = "저장하는 중";
	const MAX_RESULTS = 100; // 탐지는 1,000개까지 온다.

	const NAMES = {
		name: "이름", severity: "심각도", description: "설명", query: "검색식", group_by: "그룹 필드",
		distinct_field: "서로 다른 값을 셀 필드", threshold: "임계치", window_seconds: "평가 구간 (초)",
		// 화면의 순서다. 틀린 곳이 여럿이면 이 순서의 첫 곳에 focus를 두고 이 순서로 적는다.
		single_alert: "Alert의 단위", cooldown_seconds: "재알림 억제 시간 (초)", schedule_seconds: "실행 간격 (초)",
	};
	// 규칙의 필드는 모두 여기에 있어야 한다. PUT은 전체 교체라, 여기서 빠진 필드는 저장할 때도 켜고 끌 때도 보내지 않아 조용히 기본값이 된다.
	// 다른 곳에서 고친 것과 저장하지 않은 수정도 이 목록으로 비교한다. enabled는 폼에 없다. 켜고 끄는 것은 따로 한다.
	const FIELDS = Object.keys(NAMES);
	const UNITS = { false: "그룹마다 하나", true: "규칙에 하나" };
	const NUMBERS = ["severity", "threshold", "window_seconds", "schedule_seconds", "cooldown_seconds"];
	const DEFAULTS = { name: "", severity: 3, description: "", query: "", group_by: "", distinct_field: "", threshold: 5, window_seconds: 300, schedule_seconds: 60, cooldown_seconds: 600, single_alert: false };

	const ERROR_CODES = {
		timeout: "시간 초과", pool_timeout: "DB 연결을 얻지 못함", memory_limit: "메모리 부족", canceled: "실행이 취소됨",
		record_failed: "결과를 기록하지 못함", panic: "내부 오류", invalid_rule: "규칙을 해석할 수 없음",
	};

	// 고정된 틀이다. 값은 넣지 않고, 아래에서 모두 텍스트로 채운다.
	function field(name, control, hint, wide) {
		return `<div class="field${wide ? " wide" : ""}"><label for="rule-${name}">${NAMES[name]}</label>
			${control.replace(" ", ` id="rule-${name}" aria-describedby="rule-${name}-error rule-${name}-hint" `)}
			<small id="rule-${name}-hint">${hint}</small><div id="rule-${name}-error"></div></div>`;
	}

	const TEMPLATE = `
		<div id="rules-error" role="alert"></div>
		<p id="rules-notice" class="notice" role="status" tabindex="-1"></p>
		<section id="rules-list-view">
			<div class="search-bar">
				<p id="rules-status" class="list-status" role="status" tabindex="-1"></p>
				<button type="button" id="rules-refresh">새로 고침</button>
				<button type="button" id="rules-new" class="primary">새 규칙</button>
			</div>
			<ul id="rules-list" class="rule-list plain-list" aria-label="규칙"></ul>
		</section>
		<section id="rule-view" hidden>
			<p><a href="#/rules">규칙 목록으로</a></p>
			<h2 id="rule-title" tabindex="-1"></h2>
			<div id="rule-body">
				<div id="rule-state"></div>
				<form id="rule-form" novalidate><fieldset>
					<fieldset class="rule-group"><legend>기본</legend>
						${field("name", '<input type="text" autocomplete="off">', "200바이트까지")}
						${field("severity", '<select ><option value="5">5 치명</option><option value="4">4 높음</option><option value="3">3 보통</option><option value="2">2 낮음</option><option value="1">1 정보</option></select>', "만들 Alert의 심각도")}
						${field("description", '<textarea rows="2"></textarea>', "Alert의 설명이 됩니다. 비워도 됩니다.", true)}
					</fieldset>
					<fieldset class="rule-group"><legend>탐지 조건</legend>
						${field("query", '<textarea rows="2" spellcheck="false" autocapitalize="off" class="code"></textarea>',
							"조건을 하나 이상 씁니다. <code>|</code> 뒤의 명령은 쓸 수 없습니다. 예: <code>category=authentication action=failure</code>", true)}
						${field("group_by", '<input type="text" autocomplete="off" autocapitalize="off" spellcheck="false" list="rule-groups">',
							"이 필드의 값마다 따로 셉니다. 비우면 전체를 한 그룹으로 셉니다. <code>attributes.경로</code>도 됩니다. <span id=\"rule-group-unit\"></span>")}
						${field("distinct_field", '<input type="text" autocomplete="off" autocapitalize="off" spellcheck="false" list="rule-groups">',
							"비우면 그룹의 이벤트 수를, 쓰면 이 필드의 서로 다른 값의 수를 임계치와 비교합니다. 그룹 필드와 달라야 합니다.")}
						${field("threshold", '<input type="number" min="1">', "그룹의 이벤트나 서로 다른 값이 이 수 이상이면 탐지합니다.")}
						${field("window_seconds", '<input type="number" min="1">', "")}
					</fieldset>
					<!-- 단위에 따라 억제 시간의 뜻이 달라져 둘을 한 묶음에 둔다. 값은 숨은 입력란에 있고 라디오는 그것을 고르는 손잡이다. -->
					<fieldset class="rule-group"><legend>Alert 만들기</legend>
						<div class="field wide">
							<div id="rule-unit" class="units" role="radiogroup" aria-labelledby="rule-unit-name" aria-describedby="rule-single_alert-error rule-single_alert-hint rule-unit-warning-text rule-unit-change">
								<span id="rule-unit-name" class="field-name">Alert의 단위</span>
								<input type="hidden" id="rule-single_alert">
								<!-- 이름은 굵은 글만이고 설명은 따로 잇는다. label의 글 전체가 이름이 되면 길고, 설명 속의 낱말이 다른 입력란의 이름과 겹친다. -->
								<label><input type="radio" name="rule-unit" value="false" aria-labelledby="rule-unit-false" aria-describedby="rule-unit-false-what"> <b id="rule-unit-false">그룹마다 하나</b> <small id="rule-unit-false-what"></small></label>
								<label><input type="radio" name="rule-unit" value="true" aria-labelledby="rule-unit-true" aria-describedby="rule-unit-true-what"> <b id="rule-unit-true">규칙에 하나</b> <small id="rule-unit-true-what"></small></label>
							</div>
							<small id="rule-single_alert-hint"></small>
							<p id="rule-unit-warning" class="unit-note" hidden><span id="rule-unit-warning-text" class="state state-warning"></span></p>
							<p id="rule-unit-change" class="unit-note" hidden></p>
							<div id="rule-single_alert-error"></div>
						</div>
						${field("cooldown_seconds", '<input type="number" min="1">', "", true)}
					</fieldset>
					<fieldset class="rule-group"><legend>실행</legend>
						${field("schedule_seconds", '<input type="number" min="1">', "")}
					</fieldset>
					<datalist id="rule-groups">${["src_ip", "dst_ip", "username", "host", "process_name", "source_type", "source", "category",
						"action", "event_code", "severity"].map(function (name) { return `<option value="${name}">`; }).join("")}</datalist>
					<div id="rule-form-error" role="alert"></div>
					<div class="actions">
						<button type="submit" class="primary">저장</button>
						<button type="button" id="rule-revert">수정 취소</button>
						<button type="button" id="rule-delete">규칙 삭제</button>
						<span id="rule-working" class="note" role="status"></span>
					</div>
				</fieldset></form>
				<p id="rule-dirty" class="note">저장하지 않은 수정이 있습니다. 미리보기와 실행은 저장한 뒤에 할 수 있고, 켜기와 끄기는 저장된 내용에만 적용됩니다.</p>
				<section id="rule-check">
					<h3>저장된 규칙 시험</h3>
					<p class="note">미리보기는 저장된 규칙을 최근 이벤트로 평가할 뿐 아무것도 남기지 않습니다.</p>
					<div class="actions"><button type="button" id="rule-preview">미리보기</button><span></span><button type="button" id="rule-run">지금 실행…</button></div>
					<p class="note"><span class="state state-warning"></span>지금 실행은 꺼진 규칙도 실행하고, 임계치를 넘으면 Alert와 실행 이력을 남깁니다.</p>
					<p id="rule-check-status" class="notice" role="status" tabindex="-1"></p>
					<div id="rule-result"></div>
				</section>
			</div>
		</section>
		<dialog id="rule-delete-dialog" aria-labelledby="rule-delete-title">
			<h2 id="rule-delete-title">규칙을 삭제할까요?</h2>
			<p id="rule-delete-name"></p>
			<p>실행 이력도 함께 지워지며 되돌릴 수 없습니다. 이미 만든 Alert는 남습니다.</p>
			<div id="rule-delete-error" role="alert"></div>
			<div class="actions"><button type="button" id="rule-delete-cancel" autofocus>취소</button><button type="button" id="rule-delete-confirm" class="danger">삭제</button></div>
		</dialog>
		<dialog id="rule-run-dialog" aria-labelledby="rule-run-title">
			<h2 id="rule-run-title">규칙을 지금 실행할까요?</h2>
			<p id="rule-run-name"></p>
			<p id="rule-run-what"></p>
			<div class="actions"><button type="button" id="rule-run-cancel" autofocus>취소</button><button type="button" id="rule-run-confirm">실행</button></div>
		</dialog>`;

	// 규칙의 id마다 진행 중인 작업의 이름. PUT은 전체 교체라 읽고 쓰는 두 작업이 겹치면 이미 성공으로 알린 수정이 되돌아간다.
	// 요청은 떠나도 계속되므로 화면을 옮겨도 남긴다.
	const working = new Map();

	let $error, $notice, $status, $list, $title, $state, $checkStatus, $result, $dialog, $runDialog;
	let asked;         // 실행 확인 창에 이름을 적은 규칙
	let arming;        // 실행 확인 창의 "실행"을 켜는 타이머
	let armedAt, pressedAt; // "실행"이 켜진 때와 창 안에서 마지막으로 누르기 시작한 때(performance.now())
	let reading;       // 지금 주소에서 보낸 요청의 AbortController. 저장, 실행, 삭제는 취소하지 않고 결과만 버린다.
	let viewing;       // 주소의 id. 목록이면 null이다.
	let listedAt;      // 목록을 읽은 시각의 글. 읽는 중이거나 읽지 못했으면 비어 있다.
	let editing;       // 편집 중인 규칙. { id, rule, base, known, shown }. 목록이거나 아직 읽지 못했으면 null이다.
	//   rule   서버에서 마지막으로 읽은 규칙. 새 규칙이면 null이다.
	//   base   폼을 채운 내용
	//   known  사용자가 본, 서버에 저장된 내용. 저장하기 전에 이것과 달라졌는지 확인한다.
	//   shown  폼에 넣고 돌려받은 값. 입력란은 줄바꿈 같은 것을 바꾸므로 고쳤는지는 이것과 비교한다.
	let notice = "";   // 주소를 바꾼 다음 화면에 보여 줄 알림
	const drafts = new Map(); // 저장하지 않고 떠난 수정. 새로고침하면 사라진다.
	// 이 페이지에서 켠 규칙의 id마다 켠 시각. 켜고 끄는 것은 updated_at을 바꾸지 않아, 켠 뒤 첫 실행을 기다리는 것을 멈춘 것으로 보지 않으려고 기억한다.
	// ponytail: 페이지를 새로 읽거나 다른 사용자가 보면 모른다. 오래 꺼 둔 규칙은 첫 실행까지 "멈춤"으로 보인다. 없애려면 서버가 켠 시각을 줘야 한다.
	const turnedOn = new Map();

	// 저장하지 않은 수정은 새로고침하거나 창을 닫으면 사라진다. 그 전에 브라우저가 묻게 한다.
	// 사용자가 바뀌어 페이지를 새로 읽을 때는 login.js가 이 이름으로 푼다.
	$(window).on("beforeunload.drafts", function (event) {
		if (!drafts.size && !(editing && dirty())) return;
		event.preventDefault();
		if (event.originalEvent) event.originalEvent.returnValue = true; // preventDefault만으로는 묻지 않는 브라우저가 있다.
	});

	function path(id) { return "/rules/" + encodeURIComponent(id); }
	function input(name) { return $("#rule-" + name); }
	// 오류를 표시하고 focus를 둘 곳. 단위는 값이 숨은 입력란에 있어 고른 라디오다.
	function control(name) { return name === "single_alert" ? $("[name=rule-unit]:checked") : input(name); }
	function differs(a, b) { return FIELDS.filter(function (name) { return a[name] !== b[name]; }); }
	function spec(rule) { return Object.fromEntries(FIELDS.map(function (name) { return [name, rule[name]]; })); }

	// ---- 화면 ----

	function open($root) {
		$root.html(TEMPLATE);
		$error = $("#rules-error");
		$notice = $("#rules-notice");
		$status = $("#rules-status");
		$list = $("#rules-list");
		$title = $("#rule-title");
		$state = $("#rule-state");
		$checkStatus = $("#rule-check-status");
		$result = $("#rule-result");
		$dialog = $("#rule-delete-dialog");
		$runDialog = $("#rule-run-dialog");
		reading = new AbortController();
		editing = null;

		$("#rules-refresh").on("click", function () { readList(); });
		$("#rules-new").on("click", function () { MiniSIEM.go("rules", { id: NEW }); });
		// 위임한 것이 먼저 돈다. 고른 것을 값에 옮긴 뒤에 drawForm이 그린다.
		$("#rule-form").on("input", "[name=rule-unit]", function () { input("single_alert").val(this.value); })
			.on("submit", function (event) { event.preventDefault(); save(); }).on("input", drawForm);
		$("#rule-revert").on("click", function () {
			fill(editing.rule || DEFAULTS);
			clearProblems();
			say("수정을 취소했습니다.");
		});
		$("#rule-preview").on("click", function () { evaluate("preview"); });
		$("#rule-run").on("click", askRun);
		$("#rule-run-cancel").on("click", function () { $runDialog[0].close(); });
		$runDialog.on("pointerdown", function (event) { pressedAt = event.timeStamp; });
		// Enter를 누르고 있으면 창이 열리고 닫히기를 되풀이한다.
		$("#rule-run, #rule-run-cancel").on("keydown", function (event) { if (event.originalEvent.repeat) event.preventDefault(); });
		$("#rule-run-confirm").on("click", confirmRun);
		$("#rule-delete").on("click", askDelete);
		$("#rule-delete-cancel").on("click", function () { $dialog[0].close(); });
		$("#rule-delete-confirm").on("click", remove);
	}

	function close() {
		reading.abort();
		keepDraft();
		closeDialogs();
	}

	// 화면을 떠나거나 주소가 바뀌면 묻던 것을 거둔다. 다시 로그인했을 때도 주소를 다시 읽으므로 여기로 온다.
	function closeDialogs() {
		$dialog.add($runDialog).filter("[open]").each(function () { this.close(); });
	}

	function update(params) {
		const id = (params.get("id") || "").toLowerCase() || null; // 서버는 대문자도 받고 소문자로 응답한다.
		const previous = editing && editing.id;
		// 눌렀던 것이 사라지면 focus를 새 화면의 처음으로 옮긴다.
		const inside = $("#app-root")[0].contains(document.activeElement);
		viewing = id;
		keepDraft();
		closeDialogs();
		$error.empty();
		$("#rules-list-view").prop("hidden", !!id);
		$("#rule-view").prop("hidden", !id);
		$notice.text(notice);
		if (id) readRule(id);
		else readList(previous);
		if (notice) $notice.trigger("focus");
		else if (inside) (id ? $title : $status).trigger("focus");
		notice = "";
	}

	// 앞의 읽기를 취소하고 새로 읽는다.
	function restart() {
		reading.abort();
		return (reading = new AbortController()).signal;
	}

	function say(text) { $notice.text(text).trigger("focus"); }

	// ---- 진행 중인 작업 ----

	// 같은 규칙의 다른 작업이 진행 중이면 시작하지 않고 알린다. true를 돌려줬으면 결과를 화면에 반영하기 전에 end를 부른다.
	function begin(id, name) {
		if (working.has(id)) {
			$notice.text("이 규칙은 " + working.get(id) + "입니다. 끝난 뒤 다시 누르세요.");
			return false;
		}
		working.set(id, name);
		drawWorking();
		return true;
	}

	function end(id) {
		working.delete(id);
		drawWorking();
	}

	// 버튼은 그대로 두고 바꿔 focus가 남는다.
	function drawWorking() {
		if (reading.signal.aborted) return; // 다른 화면이다.
		$list.add($state).find(".toggle").each(function () { drawToggle($(this)); });
		if (!editing) return;
		const name = working.get(editing.id);
		$("#rule-working").text(name ? name + "입니다. 끝날 때까지 저장, 켜기와 끄기, 실행, 삭제를 할 수 없습니다." : "");
		$("#rule-form > fieldset").prop("disabled", name === SAVING); // 다른 작업 중에는 입력을 계속할 수 있다.
		$("#rule-form [type=submit], #rule-delete").prop("disabled", !!name);
		$("#rule-preview, #rule-run").prop("disabled", !!name || dirty());
	}

	// 서버에서 새로 읽은 규칙을 지금 화면에 보여 준다. 작업을 시작한 화면이 아닐 수 있다.
	function accept(rule) {
		if (reading.signal.aborted) return; // 다른 화면이다.
		if (viewing === null) {
			if (!listedAt) return readList(); // 읽는 중인 목록은 이 규칙이 바뀌기 전의 것일 수 있다.
			const $old = rowOf(rule.id);
			if ($old.length) redraw($old, function ($row) { $old.replaceWith($row); }, row(rule));
			else $list.append(row(rule));
			drawCount();
		} else if (viewing === rule.id) {
			if (!editing) {
				$error.empty();
				return readRule(rule.id);
			}
			if (differs(rule, editing.rule).length) { // 앞의 결과는 다른 규칙의 것이다.
				$checkStatus.empty();
				$result.empty();
			}
			editing.rule = rule;
			if (!dirty()) fill(rule); // 고치는 중이면 폼은 두고, 저장할 때 달라진 것을 알린다.
			else drawForm(); // 저장된 값에 견준 안내(단위를 바꿔 저장하면…)는 다시 그린다. 쓰던 글은 건드리지 않는다.
			drawRule();
		}
	}

	// $old를 $new로 바꾼다. 안에 focus가 있었으면 같은 자리의 것으로 옮기고, 다른 곳의 focus는 건드리지 않는다.
	function redraw($old, replace, $new) {
		const at = $old.find("a, button").index(document.activeElement);
		replace($new);
		if (at >= 0) $new.find("a, button").eq(at).trigger("focus");
	}

	// 실패한 요청의 오류 상자. 화면을 떠난 뒤에도 쓰므로 title에 규칙의 이름을 넣는다.
	function problem(error, title, note) {
		return format.errorBox({ ...error, title: title }).append(note ? $("<p>").text(note) : null);
	}

	// ---- 목록 ----

	// previous는 방금까지 편집하던 규칙이다. 그 줄로 focus를 돌려준다.
	function readList(previous) {
		const signal = restart();
		listedAt = "";
		$error.empty();
		$status.text("불러오는 중…");
		$list.attr("aria-busy", "true").prop("inert", true);
		api.request("GET", "/rules", { signal: signal }).then(function ({ items }) {
			if (signal.aborted) return;
			$list.removeAttr("aria-busy").prop("inert", false).empty().append(items.map(row));
			listedAt = format.readAt();
			drawCount();
			if (previous && document.activeElement === $status[0]) rowOf(previous).find("a").trigger("focus");
		}, function (error) {
			if (signal.aborted) return;
			$list.removeAttr("aria-busy").prop("inert", false).empty();
			$status.text("목록을 읽지 못했습니다.");
			$error.append(format.errorBox(error, function () { $status.trigger("focus"); readList(); }));
		});
	}

	function drawCount() {
		const rules = $list.find(".toggle").map(function () { return $(this).data("rule"); }).get();
		const unsure = rules.filter(function (rule) { return rule.unsure; }).length;
		$status.text(!rules.length ? "규칙이 없습니다. 새 규칙을 만드세요." : "규칙 " + format.count(rules.length) + "개 중 " +
			format.count(rules.filter(function (rule) { return rule.enabled && !rule.unsure; }).length) + "개 켜짐" +
			(unsure ? ", " + format.count(unsure) + "개 확인 못 함" : "") + " · " + listedAt);
	}

	function rowOf(id) { return $list.children().filter(function () { return this.dataset.id === id; }); }

	function row(rule) {
		const [state, text] = runState(rule);
		return $("<li>").attr("data-id", rule.id).append(
			toggleButton(rule),
			format.severity(rule.severity),
			$("<div>").append($("<a>").attr("href", format.link("rules", { id: rule.id })).text(rule.name), $("<small>").text(summary(rule))),
			$("<span>").addClass("state state-" + state).text(text));
	}

	function distinctText(field, count) { return "서로 다른 " + field + " " + format.count(count) + "개"; }

	function summary(rule) {
		return (rule.group_by && rule.group_by + "마다 ") + format.interval(rule.window_seconds) + " 동안 " +
			(rule.distinct_field ? distinctText(rule.distinct_field, rule.threshold) : format.count(rule.threshold) + "건") + " 이상 · " + format.interval(rule.schedule_seconds) + "마다 실행" +
			(rule.single_alert ? " · Alert는 규칙에 하나" : "");
	}

	// 마지막 실행이 지금도 규칙이 잘 돌고 있다는 뜻인지 판단한다. [상단과 같은 상태 이름, 글]을 돌려준다.
	function runState(rule) {
		if (rule.unsure) return ["unknown", "켜졌는지 확인하지 못함"];
		const run = rule.last_run;
		const last = !run ? "실행한 적 없음" :
			(run.success ? "성공" : "실패: " + (ERROR_CODES[run.error_code] || run.error_code)) + " · " + format.time(run.finished_at).slice(0, 19);
		if (!rule.enabled) return ["unknown", "꺼짐 · " + (run ? "마지막 실행 " : "") + last];
		// 방금 켠 규칙은 켠 시각부터 센다.
		const updated = Math.max(Date.parse(rule.updated_at), turnedOn.get(rule.id) || 0), finished = run ? Date.parse(run.finished_at) : 0;
		// window는 적어도 이 길이다. 실행이 이보다 늦으면 어느 평가에도 들어가지 않는 이벤트가 생길 수 있다.
		const waited = api.now() - Math.max(updated, finished);
		if (waited > 2 * (rule.schedule_seconds + SLACK_SECONDS) * 1000) {
			return ["warning", "멈춤: " + format.duration(waited) + " 동안 실행되지 않음 · " + (run ? "마지막 실행 " : "") + last];
		}
		if (finished < updated) return ["unknown", "저장한 뒤 실행 대기 중" + (run ? " · 이전 실행 " + last : "")];
		return [run.success ? "ok" : "warning", last];
	}

	// ---- 켜고 끄기 ----

	function toggleButton(rule) {
		return drawToggle($("<button>").attr({ type: "button", role: "switch" }).addClass("toggle").data("rule", rule)
			.append($("<span>")).on("click", function () { toggle(rule); }));
	}

	function drawToggle($button) {
		const rule = $button.data("rule"), name = working.get(rule.id);
		const on = rule.enabled && !rule.unsure;
		$button.attr({ "aria-checked": on, "aria-disabled": name ? "true" : null, "aria-label": rule.name + " 사용" + (name ? " (" + name + ")" : rule.unsure ? " (확인 못 함)" : "") });
		$button.children().attr("class", "state state-" + (on ? "ok" : "unknown")).text(name ? name + "…" : rule.unsure ? "확인 못 함" : on ? "켜짐" : "꺼짐");
		return $button;
	}

	// PUT은 전체 교체라 지금 저장된 내용을 다시 읽어 enabled만 바꾼다.
	async function toggle(rule) {
		const want = !rule.enabled, quoted = "'" + rule.name + "' 규칙";
		if (!begin(rule.id, want ? "켜는 중" : "끄는 중")) return;
		$error.empty();
		$notice.empty();
		const { signal } = reading;
		let saved, message = quoted + "을 " + (want ? "켰" : "껐") + "습니다.", $box, sent = false, at;
		try {
			saved = await api.request("GET", path(rule.id));
			if (differs(saved, rule).length) {
				message = "다른 곳에서 " + quoted + "을 고쳤습니다. 켜거나 끄지 않고 지금 내용을 다시 읽었습니다. 확인한 뒤 다시 누르세요.";
				if (signal.aborted) $box = problem({ message: message }, quoted + "을 켜거나 끄지 않음");
			} else if (saved.enabled !== want) {
				sent = true;
				// 응답을 받은 때로 하면 그사이 끝난 첫 실행이 켜기 전의 것으로 보인다. api.now()는 서버보다 1초까지 앞설 수 있어 그만큼 뺀다.
				at = api.now() - 1000;
				saved = await api.request("PUT", path(rule.id), { body: { ...spec(saved), enabled: want } });
			}
		} catch (error) {
			if (sent && error.unsure) { // 반영됐을 수 있다. 서버의 지금 상태를 보여 준다.
				const now = await api.request("GET", path(rule.id)).catch(function () { return null; });
				if (!now || now.enabled !== want) {
					$box = problem(error, quoted + "을 " + (want ? "켜" : "끄") + "라는 요청의 결과를 받지 못함", now ?
						"다시 읽어 보니 지금은 " + (now.enabled ? "켜져" : "꺼져") + " 있습니다." :
						"규칙을 다시 읽지도 못해 " + (want ? "켜" : "꺼") + "졌는지 알 수 없습니다. 잠시 뒤 다시 읽어 확인하세요.");
				}
				saved = now || { ...saved, unsure: true };
			} else {
				$box = problem(error, quoted + "을 켜거나 끄지 못함");
			}
		}
		end(rule.id);
		if (sent && saved && !saved.unsure) saved.enabled ? turnedOn.set(rule.id, at) : turnedOn.delete(rule.id);
		if (saved) accept(saved);
		if ($box) signal.aborted ? MiniSIEM.report($box) : $error.empty().append($box);
		else if (!signal.aborted) $notice.text(message);
	}

	// ---- 편집 ----

	function readRule(id) {
		const signal = restart();
		$title.text(id === NEW ? "새 규칙" : "규칙");
		$("#rule-body").prop("hidden", true);
		if (id === NEW) return edit(id, null);
		$state.empty();
		$("#rule-loading").remove();
		const $wait = $("<p>").attr({ id: "rule-loading", role: "status" }).text("규칙을 불러오는 중…").insertAfter($title);
		api.request("GET", path(id), { signal: signal }).then(function (rule) {
			if (!signal.aborted) edit(id, rule);
		}, function (error) {
			if (signal.aborted) return;
			if (error.status === 404) drafts.delete(id); // 다른 곳에서 지웠다. 저장할 곳도, 수정을 볼 폼도 없다.
			$error.append(format.errorBox(error, error.status === 400 || error.status === 404 ? null : function () {
				$error.empty();
				$title.trigger("focus");
				readRule(id);
			}));
		}).finally(function () { $wait.remove(); });
	}

	function edit(id, rule) {
		const draft = drafts.get(id);
		drafts.delete(id); // 이제 폼에 있다. 떠날 때 고친 것이 남아 있으면 다시 넣는다.
		editing = { id: id, rule: rule };
		clearProblems();
		$checkStatus.empty();
		$result.empty();
		$("#rule-body").prop("hidden", false);
		$("#rule-check, #rule-delete").prop("hidden", !rule);
		if (draft) {
			fill(draft.base, draft.values);
			editing.known = draft.known;
		}
		// 떠나 있는 동안 저장이 끝났으면 되살릴 것이 없다.
		if (!draft || (rule && !differs(typed(), rule).length)) fill(rule || DEFAULTS);
		else $notice.text("저장하지 않은 수정을 되살렸습니다.");
		drawRule();
	}

	function fill(base, values) {
		editing.base = editing.known = base;
		editing.shown = {};
		for (const name of FIELDS) {
			editing.shown[name] = input(name).val(base[name]).val();
			if (values) input(name).val(values[name]);
		}
		drawForm();
	}

	function dirty() { return FIELDS.some(function (name) { return input(name).val() !== editing.shown[name]; }); }

	// 폼의 내용. 고치지 않은 필드는 저장된 값을 그대로 쓴다. 비운 수는 0이 되어 서버가 거부한다.
	function typed() {
		return Object.fromEntries(FIELDS.map(function (name) {
			const value = input(name).val();
			return [name, value === editing.shown[name] ? editing.base[name] : NUMBERS.includes(name) ? Number(value) : name === "single_alert" ? value === "true" : value];
		}));
	}

	function keepDraft() {
		if (!editing) return;
		if (dirty()) {
			drafts.set(editing.id, { base: editing.base, known: editing.known,
				values: Object.fromEntries(FIELDS.map(function (name) { return [name, input(name).val()]; })) });
		} else {
			drafts.delete(editing.id);
		}
		editing = null;
	}

	// 입력에 따라 바뀌는 것. 제한은 안내일 뿐이고 판정은 서버가 한다.
	function drawForm() {
		const changed = dirty();
		const { window_seconds: span, schedule_seconds: every, cooldown_seconds: cooldown, single_alert: single, group_by: group } = typed();
		const same = function (seconds) { return Number.isInteger(seconds) && seconds > 0 ? format.interval(seconds) + ". " : ""; };
		const seconds = function (n) { return format.count(n) + "초"; };
		$("#rule-window_seconds-hint").text(same(span) + "최근 이만큼을 봅니다. 실행 간격이 " + seconds(every) + "면 " +
			seconds(2 * (every + SLACK_SECONDS)) + " 이상, 하루(86,400초) 이하");
		$("#rule-schedule_seconds-hint").text(same(every) + "켜져 있으면 이 간격으로 실행합니다. 43,170초 이하");
		// 억제 시간의 뜻은 단위를 따른다. 예의 시각은 입력한 값으로 셈한다(시작은 늘 09:00).
		const valid = Number.isInteger(cooldown) && cooldown > 0;
		$("#rule-cooldown_seconds-hint").text(same(cooldown) + (!single ? "같은 그룹의 Alert를 이 시간 동안 새로 만들지 않습니다." :
			"이 시간 동안 새로 걸린 그룹을 Alert 하나에 더합니다. " + (valid ? format.interval(cooldown) + (jong(format.interval(cooldown)) ? "이면" : "면") +
				" 09:00에 만든 Alert는 " + clockAfter(cooldown) + "까지 새 그룹을 받습니다. " : "") + "그 뒤에도 이어지면 새 Alert가 생기고, 이미 든 그룹도 다시 걸리면 거기에 듭니다.") +
			" 평가 구간(" + seconds(span) + ") 이상, 30일(2,592,000초) 이하");
		// 필드 이름 뒤에 조사를 붙이지 않는다. 받침에 따라 어긋난다. 수 앞에만 넣는다.
		const by = format.clip(group || "src_ip");
		const $units = $("[name=rule-unit]").val([String(single)]);
		$units.eq(0).siblings("small").text("임계치를 넘은 그룹마다 Alert를 따로 만듭니다. 상태와 담당자를 그룹마다 따로 정합니다. 예: " + by + " 17개가 걸리면 Alert 17건");
		$units.eq(1).siblings("small").text("억제 시간 동안 임계치를 넘은 그룹을 Alert 하나에 모읍니다. 상태와 담당자는 하나이고, 그룹 하나만 닫거나 다른 사람에게 줄 수 없습니다. " +
			"조사 중에 새 그룹이 더해지면 상태는 그대로 두고 \"새 그룹\"으로 표시합니다. 예: " + by + " 17개가 걸리면 \"" + by + " 17개\"인 Alert 1건");
		// 그룹 필드가 비면 고를 수 없다. 이미 고른 것은 몰래 바꾸지 않고 경고한다. 저장하면 서버가 거부한다.
		$units.eq(1).prop("disabled", !group && !single);
		$("#rule-single_alert-hint").text(!group && !single ? "그룹 필드가 비어 있어 \"규칙에 하나\"를 고를 수 없습니다. 전체를 한 그룹으로 세므로 Alert는 이미 하나씩 생깁니다." :
			"이미 만든 Alert는 바뀌지 않습니다.");
		// 숨긴 글도 aria-describedby로는 읽힌다. 해당하지 않으면 글을 비운다.
		const stuck = !group && single;
		$("#rule-unit-warning").prop("hidden", !stuck).children().text(stuck ? "그룹 필드가 비어 있으면 \"규칙에 하나\"로 저장할 수 없습니다. 그룹 필드를 쓰거나 \"그룹마다 하나\"를 고르세요." : "");
		// 경고가 대신하던 오류는 까닭이 없어지면 표시도 지운다. 상자로 보인 다른 오류는 저장할 때까지 둔다.
		if (!stuck && !$("#rule-single_alert-error").children().length) $("#rule-unit").removeAttr("aria-invalid");
		const turned = !!editing.rule && single !== editing.rule.single_alert;
		// 그룹 필드가 비면 전체가 한 그룹이라 어느 쪽이든 1건이다.
		$("#rule-unit-change").prop("hidden", !turned).text(!turned ? "" : "단위를 바꿔 저장하면, 지금 억제 중인 그룹이 새 방식으로 한 번 더 나옵니다. " +
			(single || !group ? "Alert 1건으로 나옵니다." : "그룹 수만큼 나옵니다(17개면 Alert 17건).") + " 놓치는 것은 없습니다.");
		$("#rule-group-unit").text(single ? "그룹 필드를 바꾸면 그 뒤의 그룹은 새 Alert에 모입니다." : "");
		$("#rule-revert").prop("hidden", !changed);
		$("#rule-dirty").prop("hidden", !changed || !editing.rule);
		drawWorking();
	}

	function jong(text) { const code = text.charCodeAt(text.length - 1) - 0xAC00; return code >= 0 && code <= 11171 && code % 28 !== 0; } // 끝 글자의 받침

	// 09:00에서 그 초가 지난 시각. 날을 넘기면 며칠 뒤인지 적는다.
	function clockAfter(seconds) {
		const total = 9 * 3600 + seconds, pad = function (n) { return String(Math.floor(n)).padStart(2, "0"); };
		const days = Math.floor(total / 86400), rest = total % 86400;
		return (days === 1 ? "다음 날 " : days ? days + "일 뒤 " : "") + pad(rest / 3600) + ":" + pad(rest % 3600 / 60) + (rest % 60 ? ":" + pad(rest % 60) : "");
	}

	// 폼 밖의, 저장된 규칙의 상태
	function drawRule() {
		const { rule } = editing;
		if (!rule) {
			$state.empty().append($("<p>").addClass("note").text("새 규칙은 꺼진 상태로 저장됩니다. 저장한 뒤 미리보기로 확인하고 켜세요."));
			return;
		}
		const [state, text] = runState(rule);
		$title.text(rule.name);
		redraw($state, function ($new) { $state.empty().append($new); }, $("<div>").addClass("actions").append(
			toggleButton(rule),
			$("<span>").addClass("state state-" + state).text(text),
			$("<a>").attr("href", format.link("alerts", { rule_id: rule.id })).text("이 규칙의 Alert")));
	}

	// ---- 저장 ----

	function clearProblems() {
		$("#rule-form-error").empty();
		$("#rule-unit").removeAttr("aria-invalid");
		for (const name of FIELDS) {
			input(name).removeAttr("aria-invalid");
			$("#rule-" + name + "-error").empty();
		}
	}

	async function save() {
		const { id, known } = editing;
		const mine = typed();
		if (!begin(id, SAVING)) return;
		clearProblems();
		say("저장하는 중…");
		let saved, theirs = [], failed, sent = false;
		try {
			if (id === NEW) {
				sent = true;
				saved = await api.request("POST", "/rules", { body: { ...mine, enabled: false } });
			} else {
				// PUT은 전체 교체이고 서버는 겹친 수정을 막지 않는다. 바로 앞에서 다시 읽어 확인한다. 그 사이의 짧은 틈은 남는다.
				saved = await api.request("GET", path(id));
				theirs = differs(saved, known).filter(function (name) { return saved[name] !== mine[name]; });
				if (!theirs.length && differs(saved, mine).length) {
					sent = true;
					saved = await api.request("PUT", path(id), { body: { ...mine, enabled: saved.enabled } });
				}
			}
		} catch (error) { failed = { ...error, unsure: sent && error.unsure }; } // 다시 읽다가 실패했으면 보낸 것이 없다.
		end(id);
		// 떠났다가 이 규칙으로 돌아왔어도 폼은 잠겨 있어 보낸 내용 그대로다.
		const here = editing && editing.id === id;
		if (here) $notice.empty();
		if (failed) return here ? showProblems(failed, mine) : reportSave(id, mine, failed);
		if (theirs.length) return here ? showConflict(saved, theirs) : reportSave(id, mine, { message: "그사이 다른 곳에서 규칙을 고쳤습니다. 다시 저장하면 바뀐 값을 보여 줍니다." });
		if (!here) { // 저장됐으니 되살릴 것이 없다.
			drafts.delete(id);
			accept(saved);
			return;
		}
		if (id === NEW) {
			editing = null;
			drafts.delete(NEW);
			notice = "꺼진 상태로 저장했습니다. 미리보기로 확인한 뒤 켜세요.";
			location.replace(format.link("rules", { id: saved.id })); // 뒤로 가면 목록이다.
			return;
		}
		editing.rule = saved;
		fill(saved);
		drawRule();
		$checkStatus.empty();
		$result.empty(); // 고치기 전 규칙의 결과다.
		say(saved.enabled ? "저장했습니다. 켜진 규칙이라 바로 적용됩니다." : "저장했습니다. 규칙은 꺼져 있습니다.");
	}

	// 폼을 떠난 뒤에 저장하지 못한 것을 알았다.
	function reportSave(id, mine, error) {
		const name = "'" + mine.name + "' " + (id === NEW ? "새 규칙" : "규칙");
		MiniSIEM.report(problem(error, name + (error.unsure ? "이 저장됐는지 알 수 없음" : "을 저장하지 못함"),
			(error.unsure && id === NEW ? "규칙 목록에 있는지 먼저 확인하세요. " : "") + "입력한 내용은 남아 있습니다.")
			.append($("<a>").attr("href", format.link("rules", { id: id })).text("입력한 내용 열기")));
	}

	function showProblems(error, mine) {
		const problems = (error.details.errors || []).filter(function ({ field }) { return FIELDS.includes(field); });
		for (const { field, message, position } of problems) {
			const $input = control(field);
			(field === "single_alert" ? $("#rule-unit") : $input).attr("aria-invalid", "true"); // 고른 단추 하나가 아니라 묶음이 틀렸다.
			// 그룹 필드가 비어 거부된 것은 이미 보이는 경고 줄이 같은 말을 한다. 상자를 따로 만들지 않는다.
			if (field === "single_alert" && !$("#rule-unit-warning").prop("hidden")) continue;
			const $box = $("<div>").addClass("error-box").append($("<p>").text((position ? position + "번째 글자: " : "") + message));
			if (position) {
				const marked = format.markQuery(mine.query, position);
				$box.append(marked.$el);
				if ($input.val() === mine.query) $input[0].setSelectionRange(marked.start, marked.end);
			}
			$("#rule-" + field + "-error").append($box);
		}
		if (problems.length) {
			const bad = FIELDS.filter(function (name) { return problems.some(function ({ field }) { return field === name; }); });
			$("#rule-form-error").append($("<p>").addClass("notice").text("저장하지 않았습니다. 표시한 " + bad.length + "곳을 고치세요: " +
				bad.map(function (name) { return NAMES[name]; }).join(", ")));
			control(bad[0]).trigger("focus");
			return;
		}
		const $box = format.errorBox(error);
		// 응답을 받지 못했으면 만들어졌을 수 있다. 수정은 다시 저장해도 결과가 같지만 새 규칙은 하나 더 생긴다.
		if (editing.id === NEW && error.unsure) {
			$box.append($("<p>").text("규칙이 이미 만들어졌을 수 있습니다. 규칙 목록을 확인한 뒤 다시 저장하세요. 입력한 내용은 남아 있습니다."));
		}
		$("#rule-form-error").append($box);
		$("#rule-form [type=submit]").trigger("focus");
	}

	function showConflict(saved, names) {
		const $box = $("<div>").addClass("error-box").append(
			$("<strong>").text("다른 곳에서 고친 규칙"),
			$("<p>").text("이 화면을 연 뒤 규칙이 바뀌어 저장하지 않았습니다. 지금 저장된 값은 아래와 같습니다."),
			$("<ul>").append(names.map(function (name) { return $("<li>").text(NAMES[name] + ": " + (saved[name] === "" ? "(값 없음)" : name === "single_alert" ? UNITS[saved[name]] : format.clip(String(saved[name])))); })),
			$("<button>").attr("type", "button").text("내 수정을 버리고 저장된 내용 불러오기").on("click", function () {
				editing.rule = saved;
				fill(saved);
				drawRule();
				clearProblems();
				say("저장된 내용을 불러왔습니다.");
			}), " ",
			$("<button>").attr("type", "button").text("지금 입력한 내용으로 덮어쓰기").on("click", function () {
				editing.known = saved;
				save();
			}));
		$("#rule-form-error").append($box);
		$box.find("button").first().trigger("focus");
	}

	// ---- 미리보기와 실행 ----

	// 실행은 지울 수 없는 Alert를 만들므로 먼저 묻는다. 실패한 뒤의 "다시 시도"도 여기로 온다.
	function askRun() {
		if (dirty()) return say("저장하지 않은 수정이 있습니다. 저장한 뒤에 실행할 수 있습니다.");
		const busy = working.get(editing.id);
		if (busy) return say("이 규칙은 " + busy + "입니다. 끝난 뒤 다시 누르세요.");
		asked = editing.rule;
		$("#rule-run-name").text("'" + asked.name + "'");
		$("#rule-run-what").text("임계치를 넘은 그룹이 있으면 " + (asked.single_alert ? "Alert 1건에 모아 만들거나 열려 있는 Alert에 더하고," : "Alert를 만들고") +
			" 실행 이력을 남깁니다. 꺼져 있는 규칙도 실행합니다. 만든 Alert는 지울 수 없습니다.");
		// 좁은 화면에서는 "실행"이 방금 누른 버튼의 자리에 뜬다. 두 번 누르면 둘째 누름이 거기에 닿으므로 잠깐 뒤에 켠다.
		// 앞에 열었던 창의 타이머가 새 창을 일찍 켜지 않게 지운다.
		clearTimeout(arming);
		armedAt = Infinity;
		const $confirm = $("#rule-run-confirm").prop("disabled", true);
		$runDialog[0].showModal();
		arming = setTimeout(function () {
			armedAt = performance.now();
			$confirm.prop("disabled", false);
		}, MiniSIEM.views.rules.armDelay);
	}

	function confirmRun(event) {
		if (this.disabled || !$runDialog[0].open) return;
		// 꺼져 있을 때 누르기 시작해 켜진 뒤에 뗀 것은 받지 않는다. 키보드의 click은 detail이 0이다.
		if (event.detail && !(pressedAt >= armedAt)) return;
		$runDialog[0].close();
		if (dirty()) return say("확인 창을 연 뒤 내용이 바뀌어 실행하지 않았습니다. 저장한 뒤 다시 누르세요.");
		evaluate("run", asked);
	}

	// 평가한 때의 수집 상태다. 나중에 상태가 바뀌어도 이 결과의 글은 그대로 둔다.
	// 갱신하지 못했거나 오래된 값은 지금의 상태가 아니다. 멈춤이었으면 그때의 일로 적고, 정상이었던 오래된 값은 모르는 것으로 한다.
	function ingestNote() {
		const { state, age, at, failed, old } = MiniSIEM.ingest();
		const text = state === "unknown" || (state === "ok" && old) ? "수집 상태를 확인하지 못했습니다. 평가한 구간에 이벤트가 다 들어왔는지 알 수 없습니다." :
			state !== "stalled" ? "" : (failed || old ? "마지막으로 확인했을 때(" + format.range(at) + ") 수집이 멈춰 있었습니다" : "수집이 멈춰 있습니다") +
				"(마지막 이벤트 " + format.duration(age) + " 전). 평가한 구간의 이벤트가 빠져 결과가 실제보다 적을 수 있습니다.";
		return text ? $("<p>").addClass("ingest-note").append($("<span>").addClass("state state-warning").text(text)) : null;
	}

	// rule은 실행 확인 창에 이름을 적은 규칙이다. 미리보기는 화면의 규칙이다.
	async function evaluate(action, rule = editing.rule) {
		const run = action === "run";
		if (!begin(rule.id, run ? "실행하는 중" : "미리 보는 중")) return;
		const { signal } = reading;
		$result.empty();
		$checkStatus.text(run ? "실행하는 중…" : "미리 보는 중…").trigger("focus");
		let data, failed, now = null;
		if (run) {
			// 저장이나 켜기처럼 직전에 다시 읽는다. 다른 곳에서 고쳤으면 창에 적은 규칙이 아니므로 실행하지 않는다.
			const saved = await api.request("GET", path(rule.id)).catch(function (error) { failed = error; });
			if (!saved || saved.updated_at !== rule.updated_at) {
				const quoted = "'" + rule.name + "' 규칙";
				end(rule.id);
				if (saved) accept(saved);
				if (saved || failed.status === 404) {
					// 다시 읽는 동안 폼을 고쳤으면 새 내용은 폼에 없다. 저장할 때 달라진 것을 알린다.
					const message = !saved ? quoted + "이 삭제되어 실행하지 않았습니다." : "다른 곳에서 " + quoted + "을 고쳐 실행하지 않았습니다." +
						(signal.aborted || dirty() ? "" : " 지금 내용을 다시 읽었습니다. 확인한 뒤 다시 누르세요.");
					if (signal.aborted) MiniSIEM.report(problem({ message: message }, quoted + "을 실행하지 않음"));
					else $checkStatus.text(message);
				} else if (signal.aborted) {
					MiniSIEM.report(problem(failed, quoted + "을 다시 읽지 못해 실행하지 않음"));
				} else {
					$checkStatus.text("규칙을 다시 읽지 못해 실행하지 않았습니다.");
					$result.append(format.errorBox(failed, askRun).attr("role", "alert"));
				}
				return;
			}
		}
		try {
			data = await api.request("POST", path(rule.id) + "/" + action, run ? {} : { signal: signal });
		} catch (error) { failed = error; }
		if (run) MiniSIEM.refresh();
		// 실행이면 마지막 실행을, 둘 다 평가한 규칙이 화면의 것과 같은지 확인한다. 실행은 떠났어도 Rules의 다른 화면에 반영한다.
		if (run ? !reading.signal.aborted : !signal.aborted && !failed) {
			now = await api.request("GET", path(rule.id)).catch(function () { return null; });
		}
		end(rule.id);
		if (now) accept(now);
		if (signal.aborted) {
			if (run && failed) MiniSIEM.report(problem(failed, "'" + rule.name + "' 규칙을 " + (failed.unsure ? "실행한 결과를 받지 못함" : "실행하지 못함")));
			return;
		}
		if (failed) {
			$checkStatus.text(!run ? "미리 보지 못했습니다." : failed.unsure ? "실행한 결과를 받지 못했습니다." : "실행하지 못했습니다.");
			$result.append(format.errorBox(failed, run ? askRun : function () { evaluate(action); }).attr("role", "alert"));
		} else {
			$checkStatus.text((run ? "실행 결과: " : "미리보기 결과: ") + (data.detections.length ? "임계치를 넘은 그룹 " +
				format.count(data.detections.length) + "개" + (data.truncated ? " 이상" : "") : "임계치를 넘은 그룹이 없습니다."));
			// updated_at은 켜고 끄는 것 말고 규칙을 고칠 때마다 바뀐다. 평가한 뒤에도 같으면 이 검색식으로 평가한 것이다.
			const same = now && now.updated_at === rule.updated_at;
			$result.append(same ? null : $("<p>").append($("<span>").addClass("state state-warning").text((now ?
				"화면을 연 뒤 다른 곳에서 규칙이 바뀌었습니다. 지금 내용을 다시 읽었습니다." : "평가한 규칙이 화면의 규칙과 같은지 확인하지 못했습니다.") +
				" 이 결과가 어느 검색식의 것인지 알 수 없어 검색 링크를 만들지 않았습니다.")), result(run ? rule : now || rule, data, run, same), ingestNote());
		}
	}

	// asked는 단위와 억제 시간을 읽을 규칙이다. 실행은 부탁한 규칙이고, 미리보기는 "실행하면"이 앞으로의 일이라 지금 저장된 규칙이다. 그사이 규칙이 바뀌었으면(same이 아니면) 검색식을 믿을 수 없어 링크를 만들지 않는다.
	function result(asked, data, run, same) {
		const { detections } = data, rule = same ? asked : null;
		const single = asked.single_alert && detections.length > 0;
		const most = detections.some(function (found) { return found.distinct_count; }) ? "서로 다른 값이 많은" : "건수가 많은";
		return [
			$("<p>").addClass("note").append(document.createTextNode(format.range(data.from, data.to) + "의 이벤트를 저장된 규칙으로 평가했습니다. " +
				(!run ? "Alert는 만들지 않았습니다." : !detections.length ? "" : single ?
					"Alert 1건을 만들었거나, 열려 있는 Alert에 그룹을 더하거나 값을 갱신했습니다. 억제 시간 안에 이미 닫은 Alert에 있던 그룹은 다시 나오지 않습니다. " :
					"Alert를 만들거나 갱신했습니다. 억제 시간 안에 이미 닫은 Alert는 바뀌지 않습니다.")),
				run && single ? $("<a>").attr("href", format.link("alerts", { rule_id: asked.id })).text("이 규칙의 Alert") : null),
			// 미리보기는 어느 그룹이 억제 중인지 모른다. 몇 개가 몇 건에 드는지는 적지 않는다.
			!run && single ? $("<p>").addClass("note").append($("<b>").text("실행하면 이 가운데 억제 중이 아닌 그룹이 Alert 하나에 모입니다."),
				" 이 규칙의 닫지 않은 Alert가 억제 시간(" + format.interval(asked.cooldown_seconds) + ") 안에 있으면 거기에 더하고, 없으면 새로 만듭니다. 억제 중인 그룹은 새로 나오지 않고, 이미 든 Alert가 열려 있으면 값만 바뀝니다.") : null,
			data.truncated ? $("<p>").append($("<span>").addClass("state state-warning")
				.text("그룹이 너무 많아 " + most + " " + format.count(detections.length) + "개만 다뤘습니다. 나머지는 탐지에서 빠집니다. 조건을 더하거나 임계치를 올리세요.")) : null,
			detections.length > MAX_RESULTS ? $("<p>").addClass("note").text(most + " 앞 " + MAX_RESULTS + "개만 표시합니다.") : null,
			$("<ul>").addClass("detections plain-list").append(detections.slice(0, MAX_RESULTS).map(function (found) {
				const query = rule && format.groupQuery(rule.query, found.group_key);
				const name = format.clip(found.group_key || "전체");
				return $("<li>").append(
					query === null ? $("<span>").attr("title", rule ? "검색 조건으로 만들 수 없는 그룹" : null).text(name) :
						$("<a>").attr({ href: format.link("search", { q: query, from: data.from, to: data.to }), title: "이 구간에서 검색" }).text(name),
					$("<span>").addClass("number").text((found.distinct_count ?
						distinctText(rule ? rule.distinct_field : "값", found.distinct_count) + " · 이벤트 " : "") + format.count(found.event_count) + "건"),
					$("<small>").text(format.time(found.first_seen) + " ~ " + format.time(found.last_seen)));
			})),
		];
	}

	// ---- 삭제 ----

	function askDelete() {
		$("#rule-delete-name").text("'" + editing.rule.name + "'");
		$("#rule-delete-error").empty();
		$("#rule-delete-confirm").prop("disabled", false);
		$dialog[0].showModal();
	}

	async function remove() {
		const { id, rule } = editing;
		if (!begin(id, "삭제하는 중")) return;
		const { signal } = reading;
		$("#rule-delete-error").empty();
		$("#rule-delete-cancel").trigger("focus");
		$("#rule-delete-confirm").prop("disabled", true);
		let failed;
		try {
			await api.request("DELETE", path(id));
		} catch (error) {
			if (error.status !== 404) failed = error; // 404면 다른 곳에서 이미 지웠다.
		}
		end(id);
		if (failed) {
			const $box = failed.unsure ?
				problem(failed, "'" + rule.name + "' 규칙이 삭제됐는지 알 수 없음", "다시 삭제하세요. 이미 지워졌으면 그대로 끝납니다.") :
				problem(failed, "'" + rule.name + "' 규칙을 삭제하지 못함");
			if (signal.aborted) return MiniSIEM.report($box);
			($dialog[0].open ? $("#rule-delete-error") : $error).append($box);
			$("#rule-delete-confirm").prop("disabled", false).trigger("focus");
			return;
		}
		drafts.delete(id);
		if (reading.signal.aborted) return; // 다른 화면이다.
		if (viewing === id) {
			editing = null;
			notice = "'" + rule.name + "' 규칙을 삭제했습니다. 이미 만든 Alert는 남아 있습니다.";
			location.replace("#/rules");
		} else if (viewing === null) {
			readList();
		}
	}

	// armDelay는 실행 확인 창이 뜬 뒤 "실행"을 누를 수 있을 때까지(ms)다. 두 번 누르기와 터치의 두 번 두드리기보다 길다.
	MiniSIEM.views.rules = { open: open, update: update, close: close, armDelay: 1000 };
})();
