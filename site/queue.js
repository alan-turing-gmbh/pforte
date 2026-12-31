// The queue of the Pforte as in internal/sched/sched.go, for the picture on
// the page: strict priority, then arrival; a client holds at most its slots;
// a model is switched once the loaded one has nothing left to do. Left out are
// leases, lingering models and the wait for memory.

export class Queue {
  constructor({ model, slots = 2, names = {} }) {
    this.model = model // the loaded model, null while one loads
    this.loading = null
    this.slots = slots
    this.names = names
    this.waiting = []
    this.running = []
    this.seq = 0
  }

  // ask queues a request of client {name, label, priority, slots} for model.
  ask(client, model) {
    const t = { id: ++this.seq, client, model, granted: false }
    this.waiting.push(t)
    this.dispatch()
    return t
  }

  // done frees the slot of a request.
  done(t) {
    this.running = this.running.filter((r) => r !== t)
    this.dispatch()
  }

  // loaded says that the model on its way is ready.
  loaded() {
    this.model = this.loading
    this.loading = null
    this.dispatch()
  }

  // line is the queue in the order it is served.
  line() {
    return [...this.waiting].sort((a, b) => b.client.priority - a.client.priority || a.id - b.id)
  }

  dispatch() {
    if (this.loading) return
    for (const t of this.line()) {
      if (t.model === this.model) {
        if (this.running.length >= this.slots) return
        if (this.overLimit(t.client)) continue
        this.waiting = this.waiting.filter((w) => w !== t)
        this.running.push(t)
        t.granted = true
        continue
      }
      if (!this.running.length) {
        this.model = null
        this.loading = t.model
      }
      return
    }
  }

  overLimit(client) {
    return this.running.filter((r) => r.client.name === client.name).length >= client.slots
  }

  // why tells why a request waits, in the words of the Pforte.
  why(t) {
    const name = (m) => this.names[m] ?? m
    const busy = [...new Set(this.running.map((r) => r.client.label))].sort().join(', ')
    if (this.loading) return this.loading === t.model ? `Loading ${name(t.model)}.` : `Loading ${name(this.loading)} first.`
    if (t.model !== this.model) return this.running.length ? `${name(this.model)} still works for ${busy}.` : `Waiting for ${name(t.model)}.`
    if (this.overLimit(t.client)) return `${t.client.label} already uses its ${plural(t.client.slots)}.`
    if (this.running.length >= this.slots) return this.slots === 1 ? `The only slot is busy (${busy}).` : `All ${plural(this.slots)} are busy (${busy}).`
    const other = this.elsewhere()
    return other ? `The model is switched to ${name(other.model)} for ${other.client.label} once the running requests are done.` : 'Waiting for a slot.'
  }

  // elsewhere is the first in line for a model that is not loaded.
  elsewhere() {
    for (const t of this.line()) {
      if (t.model !== this.model) return t
      if (!this.overLimit(t.client)) return null
    }
    return null
  }
}

const plural = (n) => (n === 1 ? '1 slot' : `${n} slots`)
