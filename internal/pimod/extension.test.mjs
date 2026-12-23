// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

import assert from 'node:assert/strict'
import { readFileSync, mkdtempSync, writeFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import test from 'node:test'

// Load the real extension.js with its socket placeholder replaced and the real mapping module beside it, as egzo writes both files.
async function loadExtension(socketPath) {
  const dir = mkdtempSync(join(tmpdir(), 'egzo-pi-ext-'))
  const extension = readFileSync(new URL('./extension.js', import.meta.url), 'utf8').replace(
    "'__EGZO_SOCKET__'",
    JSON.stringify(socketPath),
  )
  writeFileSync(join(dir, 'egzo-ahp.js'), extension)
  writeFileSync(join(dir, 'egzo-ahp-mapping.mjs'), readFileSync(new URL('./mapping.mjs', import.meta.url)))
  try {
    const mod = await import(pathToFileURL(join(dir, 'egzo-ahp.js')).href)
    const handlers = new Map()
    const pi = {
      on(name, fn) {
        handlers.set(name, fn)
      },
      getSessionName() {},
      sendUserMessage() {},
    }
    mod.default(pi)
    return { handlers, dir }
  } catch (err) {
    rmSync(dir, { recursive: true, force: true })
    throw err
  }
}

// A fake helper on a Unix socket: POST /events collects the events; GET /answer calls answer(req, res).
async function fakeHelper(socketPath, answer) {
  const events = []
  const pending = new Set()
  const server = http.createServer((req, res) => {
    if (req.method === 'POST' && req.url === '/events') {
      let body = ''
      req.on('data', (chunk) => (body += chunk))
      req.on('end', () => {
        const batch = JSON.parse(body)
        res.writeHead(204)
        res.end(() => {
          events.push(...batch.events)
        })
      })
      return
    }
    if (req.method === 'GET' && req.url.startsWith('/answer')) {
      answer(req, res)
      return
    }
    if (req.method === 'GET' && req.url.startsWith('/commands')) {
      res.writeHead(503)
      res.end()
      return
    }
    res.writeHead(404)
    res.end()
  })
  server.on('connection', (socket) => {
    pending.add(socket)
    socket.on('close', () => pending.delete(socket))
  })
  await new Promise((resolve) => server.listen(socketPath, resolve))
  return {
    events,
    async close() {
      server.closeAllConnections?.()
      for (const socket of pending) socket.destroy()
      await new Promise((resolve) => server.close(resolve))
    },
    async waitFor(check, seconds = 2) {
      const deadline = Date.now() + seconds * 1000
      while (Date.now() < deadline) {
        const found = events.find(check)
        if (found) {
          await new Promise((resolve) => setTimeout(resolve, 10))
          return found
        }
        await new Promise((resolve) => setTimeout(resolve, 10))
      }
      throw new Error('timed out; events: ' + JSON.stringify(events))
    },
  }
}

function confirmCtx(onConfirm) {
  return {
    hasUI: true,
    ui: {
      confirm(title, message, opts) {
        return onConfirm(title, message, opts)
      },
    },
  }
}

function waitUntilAborted(signal) {
  return new Promise((resolve) => {
    if (signal.aborted) return resolve(false)
    signal.addEventListener('abort', () => resolve(undefined), { once: true })
  })
}

async function withPermissionTest(mode, answer, run) {
  const base = join(tmpdir(), `egzo-pi-perm-${process.pid}-${Math.random().toString(36).slice(2)}`)
  const socketPath = base + '.sock'
  const helper = await fakeHelper(socketPath, answer)
  const env = process.env.EGZO_PERMISSIONS
  process.env.EGZO_PERMISSIONS = mode
  const { dir } = await loadExtension(socketPath)
  try {
    await run(helper)
  } finally {
    if (env === undefined) delete process.env.EGZO_PERMISSIONS
    else process.env.EGZO_PERMISSIONS = env
    await helper.close()
    rmSync(dir, { recursive: true, force: true })
  }
}

const call = { toolCallId: 'call-1', toolName: 'bash', input: { command: 'touch /tmp/x' } }

test('a chat approval answers a permission request and closes the TUI dialog', async () => {
  await withPermissionTest('default', (req, res) => {
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ answer: { approved: true } }))
  }, async (helper) => {
    let aborted = false
    const result = await globalThis.__egzoAHPPermission(call, confirmCtx((title, message, opts) => {
      assert.equal(title, 'Allow bash?')
      assert.match(message, /touch \/tmp\/x/)
      opts.signal.addEventListener('abort', () => {
        aborted = true
      })
      return waitUntilAborted(opts.signal)
    }))
    assert.equal(result, undefined)
    assert.equal(aborted, true)
    const asked = await helper.waitFor((e) => e.kind === 'permission')
    assert.deepEqual(asked, { kind: 'permission', seq: 1, boot: asked.boot, id: 'call-1', tool: 'bash', input: { command: 'touch /tmp/x' } })
  })
})

test('a chat denial blocks the tool call with the chat reason', async () => {
  await withPermissionTest('default', (req, res) => {
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ answer: { approved: false, reasonMessage: 'not in this spec' } }))
  }, async (helper) => {
    const result = await globalThis.__egzoAHPPermission(call, confirmCtx((title, message, opts) => waitUntilAborted(opts.signal)))
    assert.deepEqual(result, { block: true, reason: 'not in this spec' })
    await helper.waitFor((e) => e.kind === 'permission')
  })
})

test('a TUI answer wins over the chat and stops its poll', async () => {
  await withPermissionTest('default', (req, res) => {
    req.on('close', () => {})
    // never answers: the TUI does
  }, async (helper) => {
    const result = await globalThis.__egzoAHPPermission(call, confirmCtx(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20))
      return false
    }))
    assert.deepEqual(result, { block: true, reason: 'The person denied this tool call in the terminal.' })
    await helper.waitFor((e) => e.kind === 'permission')
  })
})

test('a helper without a waiter lets the terminal answer', async () => {
  await withPermissionTest('default', (req, res) => {
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ gone: true }))
  }, async (helper) => {
    const result = await globalThis.__egzoAHPPermission(call, confirmCtx(async () => true))
    assert.equal(result, undefined)
    await helper.waitFor((e) => e.kind === 'permission')
  })
})

test('bypass mode asks nothing and emits no permission event', async () => {
  await withPermissionTest('bypass', (req, res) => {
    res.writeHead(200)
    res.end('{}')
  }, async (helper) => {
    let asked = false
    const result = await globalThis.__egzoAHPPermission(call, confirmCtx(async () => {
      asked = true
      return true
    }))
    assert.equal(result, undefined)
    assert.equal(asked, false)
    await new Promise((resolve) => setTimeout(resolve, 50))
    assert.equal(helper.events.length, 0)
  })
})
