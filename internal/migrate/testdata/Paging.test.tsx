import { expect, open, test } from "nsh/test";

// c@example.com has 501 todos on the server: more than one page holds.
test("a todo added after more than a page of others is on screen", async () => {
  const app = await open("./App.tsx", { network: "live" });
  await app.type("email", "c@example.com");
  await app.press("send-code");
  await app.waitFor("code");
  await app.type("code", "424242");
  await app.press("sign-in");
  await app.waitFor("id:toggle:todo 501");
  await app.type("title", "the newest");
  await app.press("add");
  await app.waitFor("id:toggle:the newest");
  // The older ones are a scroll away.
  expect(app.texts()).not.toContain("todo 395");
  await app.scroll("id:todos", 4400);
  await app.waitFor("id:toggle:todo 395");
});
