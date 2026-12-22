import { app, auth, site } from 'nsh-cloud'

// The NSH Cloud site is deployed with nshc, like any app. It has no data of
// its own: the entry serves the built files in dist/ and nothing else.
export default app({
  auth: auth.emailOTP(),
  site: site.static('dist')
})
