import { expect, open, test } from "nsh/test";

// The test server stores this code for every mail it "sends" (TEST_CODE).
const CODE = "424242";

test("signs in with an email code, then adds, toggles and deletes a todo", async () => {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", "a@example.com");
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", CODE);
  await app.press("sign-in");
  await app.waitFor("who");
  expect(app.texts()).toContain("a@example.com");
  // The list arrives after the sign-in; until then the app says it is loading.
  await app.waitUntil(() => app.texts().includes("还没有待办"));

  await app.type("title", " 发布第一个 NSH 应用 ");
  await app.press("add");
  await app.waitFor("id:toggle:发布第一个 NSH 应用");
  expect(app.texts()).toContain("☐");

  await app.press("id:toggle:发布第一个 NSH 应用");
  await app.waitUntil(() => app.texts().includes("☑"));

  await app.press("id:delete:发布第一个 NSH 应用");
  await app.waitUntil(() => app.texts().includes("还没有待办"));
});

test("a session survives a restart, and signing out ends it", async () => {
  const first = await open("./App.tsx", { network: "live" });
  await first.type("email", "b@example.com");
  await first.press("send-code");
  await first.waitFor("code");
  await first.type("code", CODE);
  await first.press("sign-in");
  await first.waitFor("who");
  const kept = first.storage();

  const second = await open("./App.tsx", { network: "live", storage: kept });
  await second.waitFor("who");
  expect(second.texts()).toContain("b@example.com");
  await second.press("sign-out");
  await second.waitFor("send-code");
  expect(Object.keys(second.storage())).toEqual([]);

  // The token the first launch kept is dead on the server now.
  const third = await open("./App.tsx", { network: "live", storage: kept });
  await third.waitFor("send-code");
  expect(third.texts()).toContain("登录已过期，请重新登录");
});

test("a wrong code and a stranger's email do not sign in", async () => {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", "stranger@example.com");
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", CODE);
  await app.press("sign-in");
  await app.waitFor("error");
  expect(app.texts()).toContain("验证码不正确或已过期");
  expect(app.storage()).toEqual({});
});
