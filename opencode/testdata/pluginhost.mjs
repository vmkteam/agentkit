// pluginhost.mjs <plugin> <directory> [<changed>] sets the plugin up as
// opencode 2.5.1 does — the parts of its context Plugin uses — and passes it
// the calls on stdin, a JSON array. With changed, it then writes that source
// over the plugin's file and sets the module it has up again, as a running
// service does with a changed plugin. It prints the plugin's id, each call's
// effect and message after the plugin, and the MCP servers after the
// transform, which start with one server of the config.
//
// As in 2.5.1, the transform gets a draft of the servers — here list, get
// and set of its list, get, set, update and remove — and is not awaited: a
// server set after an await is not the service's. ctx.mcp.list answers as
// the API does, with the servers of the directory, of the config and of
// every plugin; it fails with PLUGINHOST_MCP_LIST=fail and never answers
// with PLUGINHOST_MCP_LIST=hang.
import { copyFileSync } from "node:fs"
import { pathToFileURL } from "node:url"
import { text } from "node:stream/consumers"

const [plugin, directory, changed] = process.argv.slice(2)
const mod = (await import(pathToFileURL(plugin).href)).default

let evaluate = null
const servers = new Map([["config", { type: "remote", url: "http://config.test/mcp" }]])
const setup = () =>
  mod.setup({
    location: { directory },
    permission: {
      hook: async (name, fn) => {
        if (name === "evaluate") evaluate = fn
      },
    },
    mcp: {
      transform: async (fn) => {
        const draft = {
          list: () => [...servers.entries()],
          get: (name) => servers.get(name),
          set: (name, s) => void servers.set(name, s),
        }
        fn(draft)
      },
      list: async () => {
        if (process.env.PLUGINHOST_MCP_LIST === "fail") throw new Error("the service is shutting down")
        if (process.env.PLUGINHOST_MCP_LIST === "hang") await new Promise(() => {})
        return {
          location: { directory },
          data: [...servers.keys()].map((name) => ({ name, status: { status: "connected" } })),
        }
      },
    },
  })
await setup()
if (changed) {
  copyFileSync(changed, plugin)
  await setup()
}

const out = { id: mod.id, hooked: evaluate !== null, calls: [], servers: Object.fromEntries(servers) }
for (const e of JSON.parse(await text(process.stdin))) {
  await evaluate?.(e)
  out.calls.push({ effect: e.effect, message: e.message ?? "" })
}
console.log(JSON.stringify(out))
