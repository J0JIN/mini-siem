// 로그인 상태를 맡는다. 쿠키는 브라우저의 모든 탭이 함께 쓰므로, 지금 사용자의 이름을 localStorage에 두고 탭마다 자기 사용자와 견준다.
//   세션이 끝나면   화면을 가리고 로그인을 받는다. 같은 사용자면 보던 주소와 입력하던 내용에서 잇는다.
//   사용자가 바뀌면 페이지를 새로 불러와 메모리에 있던 초안, 결과, 진행 중인 요청을 모두 버린다.
(function () {
	const { api, format } = MiniSIEM;
	const KEY = "minisiem.user";

	let user = null;    // 이 페이지를 보고 있는 사용자. 아직 모르면 null이다.
	let logins = 0;     // 이 페이지에서 로그인을 확인한 횟수
	let asking = false; // 로그인을 받는 중이다.
	let sending = false;
	let enter;          // 로그인을 확인할 때마다 부른다.

	function stored() {
		try { return localStorage.getItem(KEY); } catch { return user; /* 저장소를 쓸 수 없으면 다른 탭을 알 수 없다. */ }
	}

	function store(name) {
		try {
			if (name === null) localStorage.removeItem(KEY);
			else localStorage.setItem(KEY, name);
		} catch { /* 위와 같다. */ }
	}

	// 앞 사용자의 화면과 주소(검색식)를 버린다. 새로 불러오기 전에도 보이지 않게 한다.
	function leave() {
		$("body").prop("hidden", true);
		$(window).off("beforeunload.drafts"); // 앞 사용자의 저장하지 않은 글 때문에 새 사용자가 확인 창을 보지 않게 한다. 글은 새로 읽으면서 버려진다.
		history.replaceState(null, "", "#/overview");
		location.reload();
	}

	// 다른 탭에서 로그아웃했거나 다른 사용자가 로그인했으면 이 페이지를 버리고 true를 돌려준다.
	function left() {
		if (user === null || stored() === user) return false;
		leave();
		return true;
	}

	function ask() {
		if (asking) return;
		asking = true;
		$("#login-note").text(user === null ? "" : "로그인이 끝났습니다. 다시 로그인하면 보던 화면에서 이어집니다. 입력하던 메모는 남아 있습니다.");
		$("#login-error").empty();
		if (user !== null) $("#login-username").val(user);
		$("#login-dialog")[0].showModal();
		$(user === null ? "#login-username" : "#login-password").trigger("focus");
	}

	function accept(name) {
		const before = user === null ? stored() : user;
		store(name);
		if (before !== null && before !== name) return leave();
		user = name;
		logins++;
		$("#user-name").text(name);
		$("#user").prop("hidden", false);
		if (asking) {
			asking = false;
			$("#login-dialog")[0].close();
		}
		enter();
	}

	async function check() {
		const $root = $("#app-root");
		try {
			accept((await api.request("GET", "/me")).username);
		} catch (error) { // 401이면 api가 ask를 불렀다.
			if (error.status !== 401 && user === null) $root.empty().append(format.errorBox(error, check).attr("role", "alert"));
		}
	}

	async function submit(event) {
		event.preventDefault();
		if (sending) return;
		sending = true;
		const $button = $("#login-form button").attr("aria-disabled", "true").text("확인하는 중…");
		$("#login-error").empty();
		try {
			const { username } = await api.request("POST", "/login", { body: { username: $("#login-username").val(), password: $("#login-password").val() } });
			$("#login-password").val("");
			accept(username);
		} catch (error) {
			$("#login-error").append(format.errorBox({ ...error, title: "로그인하지 못함" }));
			if (error.status === 401) $("#login-password").val("").trigger("focus");
		}
		sending = false;
		$button.removeAttr("aria-disabled").text("로그인");
	}

	async function logout() {
		try {
			await api.request("POST", "/logout");
		} catch (error) {
			if (error.status !== 401) {
				return MiniSIEM.report(format.errorBox({ ...error, title: error.unsure ? "로그아웃됐는지 알 수 없음" : "로그아웃하지 못함" }));
			}
		}
		store(null);
		leave();
	}

	MiniSIEM.login = {
		left: left,
		count: function () { return logins; },
		ask: ask,
		asking: function () { return asking; },

		start: function (onEnter) {
			enter = onEnter;
			$("#login-form").on("submit", submit);
			$("#logout").on("click", logout);
			$("#login-dialog").on("cancel", function (event) { event.preventDefault(); })
				.on("close", function () { if (asking && !this.open) this.showModal(); }); // 브라우저가 cancel을 막지 못하게 하고 닫은 경우다.
			$(window).on("pageshow", left).on("storage", function ({ originalEvent: { key, oldValue } }) {
				if (key !== null && key !== KEY || stored() === user) return;
				if (user === null && oldValue === null) location.reload(); // 로그인을 기다리던 탭이다. 주소는 이 사용자가 연 것이다.
				else leave();
			});
			// 다른 탭에서 같은 사용자가 다시 로그인했으면 여기서는 묻지 않는다.
			$(document).on("visibilitychange", function () { if (asking && !document.hidden && !left()) check(); });
			check();
		},
	};
})();
