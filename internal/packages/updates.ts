// Asks for updates of this app's code. Written once by `nshc deploy`;
// it is yours to change, and belongs in version control. The address is in
// every app you ship, so an app that asks another one gets no more updates.
import { Storage } from 'nsh'
import { checkForPackage, downloadPackage, runningPackage, shellInfo } from 'nsh/updater'

const ORIGIN = '__ORIGIN__'
const APP = '__APP__'
const GROUP = 'nshc.updates.group'

// A number from 0 to 99 that this installation draws once and keeps. It is
// what a release to a part of the users will go by, and says nothing else.
async function group(): Promise<string> {
  const kept = await Storage.getItem(GROUP)
  if (kept !== null && /^\d{1,2}$/.test(kept)) return kept
  const drawn = String(Math.floor(Math.random() * 100))
  // A device that cannot write gets its update all the same, and draws again next time.
  await Storage.setItem(GROUP, drawn).catch(() => undefined)
  return drawn
}

/**
 * Downloads the update there is, if any, and says whether it did. It runs
 * from the next start; on the desktop, `restartToPackage()` of nsh/updater
 * starts it now. Call this once the app is up, and catch what it throws: no
 * network is no reason to stop.
 */
export async function getUpdate(): Promise<boolean> {
  const shell = shellInfo()
  if (!shell.packages) return false // run by `nsh run`, or built without "updater"
  const build = runningPackage()?.build ?? shell.build
  const url = `${ORIGIN}/v1/${APP}/${build}/${shell.nshVersion}/${await group()}/latest.json`
  if (!(await checkForPackage({ url }))) return false
  await downloadPackage()
  return true
}
