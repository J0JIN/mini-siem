// 탐색과 상단 표시를 맡는다. 화면은 MiniSIEM.views에 이름으로 등록한다.
//   open($root)     화면에 들어올 때 한 번. DOM을 만든다.
//   update(params)  들어온 직후와 주소가 바뀔 때마다. params는 주소의 URLSearchParams다.
//   close()         떠날 때. 진행 중인 요청을 취소한다. DOM은 여기서 비운다.
(function () {
	const { views, api, format } = MiniSIEM;
	let active = null; // 지금 화면의 이름

	function checkHealth() {
		const $status = $("#health-status");
		return api.health().then(function () {
			$status.text("정상");
		}, function (error) {
			// 503이면 API는 응답했고 일부 DB가 준비되지 않은 상태다.
			const components = error.body.components;
			if (!components) {
				$status.text(error.status === 0 ? "API 응답 없음" : "상태 확인 실패");
				return;
			}
			const down = Object.keys(components).filter(function (name) {
				return components[name] !== "ok";
			});
			$status.text("DB 준비 안 됨: " + down.join(", "));
		});
	}

	// 화면이 지금 보여 주는 기간을 상단에 표시한다. 화면을 바꾸면 지워진다.
	MiniSIEM.showRange = function (from, to) {
		const start = format.utcOffset(from), end = format.utcOffset(to);
		const zone = start && end && start !== end ? "시작 " + start + ", 끝 " + end : end || start;
		$("#time-range").text(format.range(from, to) + (zone && " (" + zone + ")"));
	};

	// 화면이나 조건을 바꾼다. 같은 주소로 가면 다시 조회한다.
	MiniSIEM.go = function (view, params) {
		const next = format.link(view, params);
		if (location.hash === next) route();
		else location.hash = next;
	};

	function route() {
		const [, name, query] = location.hash.match(/^#\/(\w+)(?:\?(.*))?$/s) || [];
		const $links = $("#app-nav a");
		const $link = $links.filter(function () { return this.hash === "#/" + name; });
		if (!$link.length) {
			location.replace(views.overview ? "#/overview" : "#/search");
			return;
		}
		const view = views[name];
		if (name !== active) {
			if (views[active]) views[active].close();
			active = name;
			$links.removeAttr("aria-current");
			$link.attr("aria-current", "page");
			$("#time-range").empty();
			document.title = $link.text() + " - MiniSIEM";
			const $root = $("#app-root").empty();
			if (view) view.open($root);
			else $root.append($("<p>").text($link.text() + " 화면은 준비 중입니다."));
		}
		if (view) view.update(new URLSearchParams(query));
	}

	MiniSIEM.checkHealth = checkHealth;

	$(function () {
		checkHealth();
		$(window).on("hashchange", route);
		route();
	});
})();
