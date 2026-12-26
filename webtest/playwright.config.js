const { defineConfig } = require("@playwright/test");

const ci = !!process.env.CI;

module.exports = defineConfig({
	forbidOnly: ci,
	workers: 1, // Overview는 DB 전체를 세므로 다른 테스트가 동시에 이벤트를 넣으면 안 된다.
	globalSetup: "./login.js",
	use: {
		baseURL: process.env.MINISIEM_URL || "http://127.0.0.1:8080",
		storageState: process.env.MINISIEM_STATE && JSON.parse(process.env.MINISIEM_STATE), // login.js가 넣는다.
		// CI는 버전이 고정된 Chromium을 받고, 로컬은 설치된 Chrome을 쓴다.
		channel: ci ? undefined : "chrome",
	},
});
