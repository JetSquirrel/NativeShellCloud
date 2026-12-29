// Runs the Worker on 127.0.0.1, with a bucket that is read over HTTP.
// Usage: node serve.mjs <worker.mjs> <bucket address>; prints its port.
import { createServer } from 'node:http'
import { pathToFileURL } from 'node:url'
const [script, bucket] = process.argv.slice(2)
const worker = (await import(pathToFileURL(script))).default
const FILES = {
  async get(key, o = {}) {
    const res = await fetch(bucket + '/' + key)
    if (res.status === 404) return null
    let b = Buffer.from(await res.arrayBuffer())
    if (o.range) b = b.subarray(o.range.offset, o.range.offset + o.range.length)
    return { body: new Response(b).body, json: async () => JSON.parse(b.toString()) }
  },
}
const srv = createServer(async (q, w) => {
  const res = await worker.fetch(new Request('https://updates.example.com' + q.url, { method: q.method, headers: q.headers }), { FILES })
  w.writeHead(res.status, Object.fromEntries(res.headers))
  w.end(Buffer.from(await res.arrayBuffer()))
})
srv.listen(0, '127.0.0.1', () => console.log(srv.address().port))
