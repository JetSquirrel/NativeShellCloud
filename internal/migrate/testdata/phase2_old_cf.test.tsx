import { expect, open, test } from "nsh/test";

// The test entries issue this code for every sign-in (TEST_CODE / DevCode).
const CODE = "424242";

async function signIn(email: string) {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", email);
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", CODE);
  await app.press("sign-in");
  await app.waitFor("who");
  return app;
}
async function add(app: Awaited<ReturnType<typeof signIn>>, title: string) {
  await app.type("title", title);
  await app.press("add");
  await app.waitFor("id:toggle:" + title);
}

test("the old Cloudflare end after the switch: reads work, writes say moved", async () => {
  const a = await signIn("a@example.com");
  await a.waitFor("id:toggle:临时任务");
  await a.type("title", "写到旧端");
  await a.press("add");
  await a.waitFor("error");
  expect(a.texts()).toContain("应用已迁到新地址，请更新后再试");
  expect(a.texts()).not.toContain("写到旧端");
});
