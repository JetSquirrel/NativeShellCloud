import { app, auth, collection, field, site } from 'nsh-cloud'

// The website is an Native Shell Cloud app itself: its pages are the site, and the
// notes of the demo on the home page are its one collection.
export default app({
  auth: auth.emailOTP(),
  site: site.static('dist'),
  notes: collection({
    text: field.string().trim().min(1).max(200)
  }).owner()
})
