// Rules 화면. 주소에 id가 없으면 목록, 있으면 그 규칙의 편집, id=new면 새 규칙이다. 두 화면은 주소가 바뀌거나 새로 고칠 때만 읽는다.
(function () {
	const { api, format } = MiniSIEM;

	const NEW = "new";
	const SLACK_SECONDS = 30; // 서버가 실행 간격에 더하는 여유. internal/detection의 scheduleSlack과 같다.
	const MAX_RESULTS = 100; // 탐지는 1,000개까지 온다.

	const NAMES = {
		name: "이름", severity: "심각도", description: "설명", query: "검색식", group_by: "그룹 필드",
		threshold: "임계치 (건)", window_seconds: "평가 구간 (초)", schedule_seconds: "실행 간격 (초)", cooldown_seconds: "재알림 억제 시간 (초)",
	};
	const FIELDS = Object.keys(NAMES); // enabled는 폼에 없다. 켜고 끄는 것은 따로 한다.
	const NUMBERS = ["severity", "threshold", "window_seconds", "schedule_seconds", "cooldown_seconds"];
	const DEFAULTS = { name: "", severity: 3, description: "", query: "", group_by: "", threshold: 5, window_seconds: 300, schedule_seconds: 60, cooldown_seconds: 600 };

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
					<div class="rule-fields">
						${field("name", '<input type="text" autocomplete="off">', "200바이트까지")}
						${field("severity", '<select ><option value="5">5 치명</option><option value="4">4 높음</option><option value="3">3 보통</option><option value="2">2 낮음</option><option value="1">1 정보</option></select>', "만들 Alert의 심각도")}
						${field("description", '<textarea rows="2"></textarea>', "Alert의 설명이 됩니다. 비워도 됩니다.", true)}
						${field("query", '<textarea rows="2" spellcheck="false" autocapitalize="off" class="code"></textarea>',
							"조건을 하나 이상 씁니다. <code>|</code> 뒤의 명령은 쓸 수 없습니다. 예: <code>category=authentication action=failure</code>", true)}
						${field("group_by", '<input type="text" autocomplete="off" autocapitalize="off" spellcheck="false" list="rule-groups">',
							"이 필드의 값마다 따로 셉니다. 비우면 전체를 한 그룹으로 셉니다. <code>attributes.경로</code>도 됩니다.")}
						${field("threshold", '<input type="number" min="1">', "그룹의 이벤트가 이 건수 이상이면 탐지합니다.")}
						${field("window_seconds", '<input type="number" min="1">', "")}
						${field("schedule_seconds", '<input type="number" min="1">', "")}
						${field("cooldown_seconds", '<input type="number" min="1">', "")}
					</div>
					<datalist id="rule-groups">${["src_ip", "dst_ip", "username", "host", "process_name", "source_type", "source", "category",
						"action", "event_code", "severity"].map(function (name) { return `<option value="${name}">`; }).join("")}</datalist>
					<div id="rule-form-error" role="alert"></div>
					<div class="actions">
						<button type="submit" class="primary">저장</button>
						<button type="button" id="rule-revert">수정 취소</button>
						<button type="button" id="rule-delete">규칙 삭제</button>
					</div>
				</fieldset></form>
				<p id="rule-dirty" class="note">저장하지 않은 수정이 있습니다. 미리보기와 실행은 저장한 뒤에 할 수 있고, 켜기와 끄기는 저장된 내용에만 적용됩니다.</p>
				<section id="rule-check">
					<h3>저장된 규칙 시험</h3>
					<p class="note">미리보기는 저장된 규칙을 최근 이벤트로 평가할 뿐 아무것도 남기지 않습니다. 지금 실행은 꺼진 규칙도 실행해 Alert와 실행 이력을 남깁니다.</p>
					<div class="actions"><button type="button" id="rule-preview">미리보기</button><button type="button" id="rule-run">지금 실행</button></div>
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
		</dialog>`;

	let $error, $notice, $status, $list, $title, $state, $checkStatus, $result, $dialog;
	let reading;       // 지금 주소에서 보낸 요청의 AbortController. 저장, 실행, 삭제는 취소하지 않고 결과만 버린다.
	let editing;       // 편집 중인 규칙. { id, rule, base, known, shown }. 목록이거나 아직 읽지 못했으면 null이다.
	//   rule   서버에서 마지막으로 읽은 규칙. 새 규칙이면 null이다.
	//   base   폼을 채운 내용
	//   known  사용자가 본, 서버에 저장된 내용. 저장하기 전에 이것과 달라졌는지 확인한다.
	//   shown  폼에 넣고 돌려받은 값. 입력란은 줄바꿈 같은 것을 바꾸므로 고쳤는지는 이것과 비교한다.
	let notice = "";   // 주소를 바꾼 다음 화면에 보여 줄 알림
	const drafts = new Map(); // 저장하지 않고 떠난 수정. 새로고침하면 사라진다.

	function path(id) { return "/rules/" + encodeURIComponent(id); }
	function input(name) { return $("#rule-" + name); }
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
		reading = new AbortController();
		editing = null;

		$("#rules-refresh").on("click", function () { readList(); });
		$("#rules-new").on("click", function () { MiniSIEM.go("rules", { id: NEW }); });
		$("#rule-form").on("submit", function (event) { event.preventDefault(); save(); }).on("input", drawForm);
		$("#rule-revert").on("click", function () {
			fill(editing.rule || DEFAULTS);
			clearProblems();
			say("수정을 취소했습니다.");
		});
		$("#rule-preview").on("click", function () { evaluate("preview"); });
		$("#rule-run").on("click", function () { evaluate("run"); });
		$("#rule-delete").on("click", askDelete);
		$("#rule-delete-cancel").on("click", function () { $dialog[0].close(); });
		$("#rule-delete-confirm").on("click", remove);
	}

	function close() {
		reading.abort();
		keepDraft();
		if ($dialog[0].open) $dialog[0].close();
	}

	function update(params) {
		const id = params.get("id") || null;
		const previous = editing && editing.id;
		// 눌렀던 것이 사라지면 focus를 새 화면의 처음으로 옮긴다.
		const inside = $("#app-root")[0].contains(document.activeElement);
		reading.abort();
		reading = new AbortController();
		keepDraft();
		if ($dialog[0].open) $dialog[0].close();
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

	function say(text) { $notice.text(text).trigger("focus"); }

	// ---- 목록 ----

	// previous는 방금까지 편집하던 규칙이다. 그 줄로 focus를 돌려준다.
	function readList(previous) {
		reading.abort();
		const { signal } = reading = new AbortController();
		$error.empty();
		$status.text("불러오는 중…");
		$list.attr("aria-busy", "true").prop("inert", true);
		api.request("GET", "/rules", { signal: signal }).then(function ({ items }) {
			if (signal.aborted) return;
			$list.removeAttr("aria-busy").prop("inert", false).empty().append(items.map(row));
			$status.text(!items.length ? "규칙이 없습니다. 새 규칙을 만드세요." : "규칙 " + format.count(items.length) + "개 중 " +
				format.count(items.filter(function (rule) { return rule.enabled; }).length) + "개 켜짐 · " + format.readAt());
			if (previous && document.activeElement === $status[0]) rowOf(previous).find("a").trigger("focus");
		}, function (error) {
			if (signal.aborted) return;
			$list.removeAttr("aria-busy").prop("inert", false).empty();
			$status.text("목록을 읽지 못했습니다.");
			$error.append(format.errorBox(error, function () { $status.trigger("focus"); readList(); }));
		});
	}

	function rowOf(id) { return $list.children().filter(function () { return this.dataset.id === id; }); }

	function row(rule) {
		const [state, text] = runState(rule);
		return $("<li>").attr("data-id", rule.id).append(
			toggleButton(rule, function (saved, message) {
				const $row = row(saved);
				rowOf(rule.id).replaceWith($row);
				$row.find("button").trigger("focus");
				$notice.text(message);
			}),
			format.severity(rule.severity),
			$("<div>").append($("<a>").attr("href", format.link("rules", { id: rule.id })).text(rule.name), $("<small>").text(summary(rule))),
			$("<span>").addClass("state state-" + state).text(text));
	}

	function summary(rule) {
		return (rule.group_by && rule.group_by + "마다 ") + format.interval(rule.window_seconds) + " 동안 " + format.count(rule.threshold) +
			"건 이상 · " + format.interval(rule.schedule_seconds) + "마다 실행";
	}

	// 마지막 실행이 지금도 규칙이 잘 돌고 있다는 뜻인지 판단한다. [상단과 같은 상태 이름, 글]을 돌려준다.
	function runState(rule) {
		const run = rule.last_run;
		const last = !run ? "실행한 적 없음" :
			(run.success ? "성공" : "실패: " + (ERROR_CODES[run.error_code] || run.error_code)) + " · " + format.time(run.finished_at).slice(0, 19);
		if (!rule.enabled) return ["unknown", "꺼짐 · " + (run ? "마지막 실행 " : "") + last];
		const updated = Date.parse(rule.updated_at), finished = run ? Date.parse(run.finished_at) : 0;
		// window는 적어도 이 길이다. 실행이 이보다 늦으면 어느 평가에도 들어가지 않는 이벤트가 생길 수 있다.
		const waited = api.now() - Math.max(updated, finished);
		if (waited > 2 * (rule.schedule_seconds + SLACK_SECONDS) * 1000) {
			return ["warning", "멈춤: " + format.duration(waited) + " 동안 실행되지 않음 · " + (run ? "마지막 실행 " : "") + last];
		}
		if (finished < updated) return ["unknown", "저장한 뒤 실행 대기 중" + (run ? " · 이전 실행 " + last : "")];
		return [run.success ? "ok" : "warning", last];
	}

	// ---- 켜고 끄기 ----

	// show(규칙, 알림)는 서버에 저장된 규칙을 화면에 다시 그린다.
	function toggleButton(rule, show) {
		return $("<button>").attr({ type: "button", role: "switch", "aria-checked": rule.enabled, "aria-label": rule.name + " 사용" }).addClass("toggle")
			.append($("<span>").addClass("state state-" + (rule.enabled ? "ok" : "unknown")).text(rule.enabled ? "켜짐" : "꺼짐"))
			.on("click", function () { toggle(rule, $(this), show); });
	}

	// PUT은 전체 교체라 지금 저장된 내용을 다시 읽어 enabled만 바꾼다.
	async function toggle(rule, $button, show) {
		if ($button.attr("aria-busy")) return;
		const verb = rule.enabled ? "껐" : "켰";
		$button.attr("aria-busy", "true").children().text(rule.enabled ? "끄는 중…" : "켜는 중…");
		$error.empty();
		$notice.empty();
		const { signal } = reading;
		let saved, message = "'" + rule.name + "' 규칙을 " + verb + "습니다.";
		try {
			saved = await api.request("GET", path(rule.id));
			if (differs(saved, rule).length) {
				message = "다른 곳에서 '" + rule.name + "' 규칙을 고쳤습니다. 켜거나 끄지 않고 지금 내용을 다시 읽었습니다. 확인한 뒤 다시 누르세요.";
			} else if (saved.enabled === rule.enabled) {
				saved = await api.request("PUT", path(rule.id), { body: { ...spec(saved), enabled: !rule.enabled } });
			}
		} catch (error) {
			if (signal.aborted) return;
			show(rule, "");
			$error.empty().append(format.errorBox({ ...error, title: "'" + rule.name + "' 규칙을 켜거나 끄지 못함" }));
			return;
		}
		if (!signal.aborted) show(saved, message);
	}

	// ---- 편집 ----

	function readRule(id) {
		const { signal } = reading;
		$title.text(id === NEW ? "새 규칙" : "규칙");
		$("#rule-body").prop("hidden", true);
		if (id === NEW) return edit(id, null);
		$state.empty();
		const $wait = $("<p>").attr({ id: "rule-loading", role: "status" }).text("규칙을 불러오는 중…").insertAfter($title);
		api.request("GET", path(id), { signal: signal }).then(function (rule) {
			if (!signal.aborted) edit(id, rule);
		}, function (error) {
			if (signal.aborted) return;
			$error.append(format.errorBox(error, error.status === 400 || error.status === 404 ? null : function () {
				$error.empty();
				$title.trigger("focus");
				readRule(id);
			}));
		}).finally(function () { $wait.remove(); });
	}

	function edit(id, rule) {
		const draft = drafts.get(id);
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
			return [name, value === editing.shown[name] ? editing.base[name] : NUMBERS.includes(name) ? Number(value) : value];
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
		const { window_seconds: span, schedule_seconds: every, cooldown_seconds: cooldown } = typed();
		const same = function (seconds) { return Number.isInteger(seconds) && seconds > 0 ? format.interval(seconds) + ". " : ""; };
		const seconds = function (n) { return format.count(n) + "초"; };
		$("#rule-window_seconds-hint").text(same(span) + "최근 이만큼을 봅니다. 실행 간격이 " + seconds(every) + "면 " +
			seconds(2 * (every + SLACK_SECONDS)) + " 이상, 하루(86,400초) 이하");
		$("#rule-schedule_seconds-hint").text(same(every) + "켜져 있으면 이 간격으로 실행합니다. 43,170초 이하");
		$("#rule-cooldown_seconds-hint").text(same(cooldown) + "같은 그룹의 Alert를 이 시간 동안 새로 만들지 않습니다. 평가 구간(" + seconds(span) + ") 이상, 30일(2,592,000초) 이하");
		$("#rule-revert").prop("hidden", !changed);
		$("#rule-dirty").prop("hidden", !changed || !editing.rule);
		$("#rule-preview, #rule-run").prop("disabled", changed);
	}

	// 폼 밖의, 저장된 규칙의 상태
	function drawRule() {
		const { rule } = editing;
		if (!rule) {
			$state.empty().append($("<p>").addClass("note").text("새 규칙은 꺼진 상태로 저장됩니다. 저장한 뒤 미리보기로 확인하고 켜세요."));
			return;
		}
		const focused = $state[0].contains(document.activeElement);
		const [state, text] = runState(rule);
		$title.text(rule.name);
		$state.empty().append($("<div>").addClass("actions").append(
			toggleButton(rule, function (saved, message) {
				accept(saved);
				$state.find("button").trigger("focus");
				$notice.text(message);
			}),
			$("<span>").addClass("state state-" + state).text(text),
			$("<a>").attr("href", format.link("alerts", { rule_id: rule.id })).text("이 규칙의 Alert")));
		if (focused) $state.find("button").trigger("focus");
	}

	// 서버에서 새로 읽은 규칙을 보여 준다. 고치는 중이면 폼은 두고, 저장할 때 달라진 것을 알린다.
	function accept(rule) {
		editing.rule = rule;
		if (!dirty()) fill(rule);
		drawRule();
	}

	// ---- 저장 ----

	function clearProblems() {
		$("#rule-form-error").empty();
		for (const name of FIELDS) {
			input(name).removeAttr("aria-invalid");
			$("#rule-" + name + "-error").empty();
		}
	}

	async function save() {
		const { id, known } = editing;
		const { signal } = reading;
		const mine = typed();
		const $fields = $("#rule-form fieldset");
		clearProblems();
		say("저장하는 중…");
		$fields.prop("disabled", true);
		let saved, theirs = [], failed;
		try {
			if (id === NEW) {
				saved = await api.request("POST", "/rules", { body: { ...mine, enabled: false } });
			} else {
				// PUT은 전체 교체이고 서버는 겹친 수정을 막지 않는다. 바로 앞에서 다시 읽어 확인한다. 그 사이의 짧은 틈은 남는다.
				saved = await api.request("GET", path(id));
				theirs = differs(saved, known).filter(function (name) { return saved[name] !== mine[name]; });
				if (!theirs.length && differs(saved, mine).length) {
					saved = await api.request("PUT", path(id), { body: { ...mine, enabled: saved.enabled } });
				}
			}
		} catch (error) { failed = error; }
		if (signal.aborted) { // 떠난 뒤에 저장됐으면 되살릴 것이 없다.
			const draft = drafts.get(id);
			if (!failed && !theirs.length && draft && editing?.id !== id) drafts.delete(id);
			return;
		}
		$fields.prop("disabled", false);
		$notice.empty();
		if (failed) return showProblems(failed, mine);
		if (theirs.length) return showConflict(saved, theirs);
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

	function showProblems(error, mine) {
		const problems = (error.details.errors || []).filter(function ({ field }) { return FIELDS.includes(field); });
		for (const { field, message, position } of problems) {
			const $input = input(field).attr("aria-invalid", "true");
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
			input(bad[0]).trigger("focus");
			return;
		}
		const $box = format.errorBox(error);
		// 응답을 받지 못했으면 만들어졌을 수 있다. 수정은 다시 저장해도 결과가 같지만 새 규칙은 하나 더 생긴다.
		if (editing.id === NEW && !(error.status >= 400 && error.status < 500)) {
			$box.append($("<p>").text("규칙이 이미 만들어졌을 수 있습니다. 규칙 목록을 확인한 뒤 다시 저장하세요. 입력한 내용은 남아 있습니다."));
		}
		$("#rule-form-error").append($box);
		$("#rule-form [type=submit]").trigger("focus");
	}

	function showConflict(saved, names) {
		const $box = $("<div>").addClass("error-box").append(
			$("<strong>").text("다른 곳에서 고친 규칙"),
			$("<p>").text("이 화면을 연 뒤 규칙이 바뀌어 저장하지 않았습니다. 지금 저장된 값은 아래와 같습니다."),
			$("<ul>").append(names.map(function (name) { return $("<li>").text(NAMES[name] + ": " + (saved[name] === "" ? "(값 없음)" : format.clip(String(saved[name])))); })),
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

	async function evaluate(action) {
		const { rule } = editing;
		const { signal } = reading;
		const run = action === "run";
		$result.empty();
		$checkStatus.text(run ? "실행하는 중…" : "미리 보는 중…").trigger("focus");
		$("#rule-preview, #rule-run").prop("disabled", true);
		let data, failed;
		try {
			data = await api.request("POST", path(rule.id) + "/" + action, run ? {} : { signal: signal });
		} catch (error) { failed = error; }
		if (run) MiniSIEM.refresh();
		if (signal.aborted) return;
		drawForm();
		if (failed) {
			$checkStatus.text(run ? "실행하지 못했습니다." : "미리 보지 못했습니다.");
			$result.append(format.errorBox(failed, function () { evaluate(action); }).attr("role", "alert"));
		} else {
			$checkStatus.text((run ? "실행 결과: " : "미리보기 결과: ") + (data.detections.length ? "임계치를 넘은 그룹 " +
				format.count(data.detections.length) + "개" + (data.truncated ? " 이상" : "") : "임계치를 넘은 그룹이 없습니다."));
			$result.append(result(rule, data, run));
		}
		if (!run) return;
		api.request("GET", path(rule.id), { signal: signal }).then(function (now) {
			if (!signal.aborted) accept(now);
		}, function () { /* 실행 결과는 이미 보여 줬다. 마지막 실행 표시만 앞의 값으로 남는다. */ });
	}

	function result(rule, data, run) {
		const { detections } = data;
		return [
			$("<p>").addClass("note").text(format.range(data.from, data.to) + "의 이벤트를 저장된 규칙으로 평가했습니다. " +
				(!run ? "Alert는 만들지 않았습니다." : detections.length ? "Alert를 만들거나 갱신했습니다. 억제 시간 안에 이미 닫은 Alert는 바뀌지 않습니다." : "")),
			data.truncated ? $("<p>").append($("<span>").addClass("state state-warning")
				.text("그룹이 너무 많아 건수가 많은 " + format.count(detections.length) + "개만 다뤘습니다. 나머지는 탐지에서 빠집니다. 조건을 더하거나 임계치를 올리세요.")) : null,
			detections.length > MAX_RESULTS ? $("<p>").addClass("note").text("건수가 많은 앞 " + MAX_RESULTS + "개만 표시합니다.") : null,
			$("<ul>").addClass("detections plain-list").append(detections.slice(0, MAX_RESULTS).map(function (found) {
				const query = format.groupQuery(rule.query, found.group_key);
				const name = format.clip(found.group_key || "전체");
				return $("<li>").append(
					query === null ? $("<span>").attr("title", "검색 조건으로 만들 수 없는 그룹").text(name) :
						$("<a>").attr({ href: format.link("search", { q: query, from: data.from, to: data.to }), title: "이 구간에서 검색" }).text(name),
					$("<span>").addClass("number").text(format.count(found.event_count) + "건"),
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
		const { signal } = reading;
		$("#rule-delete-error").empty();
		$("#rule-delete-cancel").trigger("focus");
		$("#rule-delete-confirm").prop("disabled", true);
		try {
			await api.request("DELETE", path(id));
		} catch (error) {
			if (error.status !== 404) { // 404면 다른 곳에서 이미 지웠다.
				if (signal.aborted) return;
				($dialog[0].open ? $("#rule-delete-error") : $error).append(format.errorBox({ ...error, title: "삭제하지 못함: " + error.title }));
				$("#rule-delete-confirm").prop("disabled", false).trigger("focus");
				return;
			}
		}
		drafts.delete(id);
		if (signal.aborted) return;
		editing = null;
		notice = "'" + rule.name + "' 규칙을 삭제했습니다. 이미 만든 Alert는 남아 있습니다.";
		location.replace("#/rules");
	}

	MiniSIEM.views.rules = { open: open, update: update, close: close };
})();
