const { request } = require("@playwright/test");

// 한 번 로그인한 세션을 모든 테스트가 쓴다. 쿠키는 파일이 아니라 환경 변수로 넘기고 끝나면 로그아웃한다.
// 환경 변수가 없으면 로그인하지 않는다. 서버가 필요 없는 QUnit 테스트만 실행할 때다.
module.exports = async ({ projects: [{ use: { baseURL } }] }) => {
	const { MINISIEM_USER: username, MINISIEM_PASSWORD: password } = process.env;
	if (!username || !password) return;
	const api = await request.newContext({ baseURL });
	const response = await api.post("/api/v1/login", { data: { username, password } });
	if (!response.ok()) throw new Error("로그인하지 못함: HTTP " + response.status());
	process.env.MINISIEM_STATE = JSON.stringify(await api.storageState());
	return async () => {
		await api.post("/api/v1/logout");
		await api.dispose();
	};
};
