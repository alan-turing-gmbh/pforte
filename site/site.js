// Brings the page to life: the gate with its queue, the chart of the
// measurement and the copy buttons. Without it the page still says everything.
import { Queue } from './queue.js'

const $ = (selector) => document.querySelector(selector)
const SVG = 'http://www.w3.org/2000/svg'
const shape = (tag, attributes = {}, text) => {
  const el = document.createElementNS(SVG, tag)
  for (const [k, v] of Object.entries(attributes)) el.setAttribute(k, v)
  if (text !== undefined) el.textContent = text
  return el
}
const element = (tag, attributes = {}, ...children) => {
  const el = document.createElement(tag)
  Object.assign(el, attributes)
  el.append(...children)
  return el
}
const near = (a, b, step) => (Math.abs(b - a) <= step ? b : a + Math.sign(b - a) * step)

// --- the gate -------------------------------------------------------------------

{
  const clients = {
    editor: { name: 'editor', label: 'Editor', priority: 20, slots: 1, length: 98, middle: -46, speed: 430, work: 3 },
    chat: { name: 'chat', label: 'Chat', priority: 15, slots: 1, length: 110, middle: -54, speed: 370, work: 4 },
    bench: { name: 'bench', label: 'Benchmark', priority: 10, slots: 2, length: 134, middle: -66, speed: 330, work: 5.5 },
  }
  const queue = new Queue({ model: 'my-model', slots: 2, names: { 'my-model': 'My Model', 'small-model': 'Small Model' } })
  // places in the picture: where the first one waits, the lanes, the bays
  const STOP = 964, LANE = 592, PASSING = 610, DOCK = 566, BAYS = [1252, 1414], GAP = 14, FULL = 7
  const cars = new Map()
  const road = $('#cars'), svg = $('#scene')
  const still = matchMedia('(prefers-reduced-motion: reduce)')
  let now = 10, playing = false, boom = 0, shutter = 0, loadedAt = 0, busyUntil = -1, pilotAt = 14, pilotStep = 0, benchAt = 0, drawn = 0

  function add(name, model, since = now) {
    const client = clients[name]
    const el = shape('g')
    el.append(shape('use', { href: '#' + name }), shape('text', { class: 'name', x: client.middle, y: 27 }, name))
    road.append(el)
    const ticket = queue.ask(client, model)
    cars.set(ticket, { el, client, since, x: Math.min(leftEdge(), tail()) - 60, y: LANE, v: 0, at: 'line', bay: -1 })
    return ticket
  }

  // the edges of the picture, in its own units: it is cropped on small screens
  const unit = () => svg.getBoundingClientRect().width / 1440
  const leftEdge = () => -svg.getBoundingClientRect().left / unit()
  const rightEdge = () => (innerWidth - svg.getBoundingClientRect().left) / unit()
  const tail = () => Math.min(STOP, ...[...cars.values()].filter((c) => c.at === 'line').map((c) => c.x - c.client.length))

  // settle gives a bay to everyone the queue let in
  function settle(quiet) {
    for (const t of [...queue.running].sort((a, b) => a.id - b.id)) {
      const car = cars.get(t)
      if (car.at !== 'line') continue
      const taken = queue.running.map((r) => cars.get(r)).filter((c) => c.at === 'in').map((c) => c.bay)
      car.bay = taken.includes(0) ? 1 : 0
      car.at = 'in'
      car.granted = now
      car.ends = Infinity
      if (quiet) continue
      const passed = queue.waiting.filter((w) => w.id < t.id).length
      say(`${car.client.label} goes in with priority ${car.client.priority}` + (passed ? `, before ${passed === 1 ? 'one request' : passed + ' requests'} that came earlier.` : now - car.since < 0.4 ? ': a slot is free.' : ', next in line.'))
    }
    if (queue.loading && !loadedAt) {
      loadedAt = now + 3
      say(`The bays are empty, so the model is switched to ${queue.names[queue.loading]}.`)
    }
  }

  const say = (text) => { $('#said').textContent = text }

  function work() {
    for (const t of [...queue.running]) {
      const car = cars.get(t)
      if (car.ends === Infinity && car.x === BAYS[car.bay]) car.ends = now + car.client.work * (0.85 + Math.random() * 0.3)
      if (now < car.ends) continue
      car.at = 'out'
      queue.done(t)
      settle()
    }
    if (queue.loading && now >= loadedAt) {
      loadedAt = 0
      queue.loaded()
      settle()
    }
    // the benchmark never runs out of questions, the others come by now and then
    if (queue.waiting.filter((t) => t.client.name === 'bench').length < 2 && now > benchAt) {
      benchAt = now + 1.4
      add('bench', 'my-model')
      settle()
    }
    if (now > pilotAt && now > busyUntil) {
      const [name, model] = [['editor', 'my-model'], ['chat', 'my-model'], ['editor', 'my-model'], ['chat', 'small-model']][pilotStep++ % 4]
      pilotAt = now + 7
      if (!queue.waiting.some((t) => t.client.name === name)) {
        add(name, model)
        settle()
      }
    }
  }

  function move(dt) {
    const line = queue.line().map((t) => cars.get(t))
    let place = STOP
    for (const car of line) {
      car.goal = place
      place -= car.client.length + GAP
    }
    const waiting = [...line]
    for (const [t, car] of cars) {
      let lane = LANE
      if (car.at === 'in') {
        car.goal = BAYS[car.bay]
        if (car.x > car.goal - 110) lane = DOCK
        if (car.x <= STOP + 1 && boom < 55) car.goal = Math.min(car.goal, Math.max(STOP, car.x))
      }
      if (car.at === 'out') car.goal = rightEdge() + 180
      // whoever goes first drives round those who stand in the way
      const behind = car.at === 'line' ? line.indexOf(car) : -1
      if (car.at !== 'out' && car.x < STOP + 40 && waiting.some((o) => o !== car && line.indexOf(o) > behind && o.x > car.x - 6)) lane = PASSING
      // nobody runs into the one before
      if (car.at !== 'out' && lane === LANE) {
        for (const o of cars.values()) {
          if (o !== car && o.x > car.x && o.y < PASSING - 4 && o.y > DOCK + 6 && (o.at !== 'line' || car.at === 'line')) car.goal = Math.min(car.goal, Math.max(o.x - o.client.length - GAP, Math.min(car.x, car.goal)))
        }
      }
      const way = car.goal - car.x
      if (still.matches) {
        car.x = car.goal
        car.y = lane === PASSING ? LANE : lane
      } else {
        const limit = way < 0 ? 190 : Math.min(car.client.speed, Math.sqrt(2 * 520 * Math.abs(way)) + 8)
        car.v = Math.min(car.v + 620 * dt, limit)
        car.x = near(car.x, car.goal, car.v * dt)
        if (car.x === car.goal) car.v = 0
        car.y = near(car.y, lane, 95 * dt)
      }
      if (car.at === 'out' && car.x >= car.goal - 20) {
        car.el.remove()
        cars.delete(t)
      }
    }
    const passing = [...cars.values()].some((c) => c.at === 'in' && c.x > STOP - 190 && c.x < STOP + 230)
    boom = still.matches ? (passing ? 78 : 0) : near(boom, passing ? 78 : 0, 260 * dt)
    shutter = still.matches ? +!!queue.loading : near(shutter, queue.loading ? 1 : 0, 1.7 * dt)
  }

  function draw() {
    const order = [...cars.values()].sort((a, b) => a.y - b.y)
    order.forEach((car, i) => {
      if (road.children[i] !== car.el) road.insertBefore(car.el, road.children[i] ?? null)
      car.el.setAttribute('transform', `translate(${car.x.toFixed(1)} ${car.y.toFixed(1)})`)
    })
    $('#boom').setAttribute('transform', `rotate(${boom.toFixed(1)} 1078 536)`)
    $('#signal').setAttribute('class', boom > 40 ? 'go' : 'stop')
    $('#shutters').setAttribute('transform', `translate(0 ${460 * (1 - shutter)}) scale(1 ${shutter})`)
  }

  // the same state as pforte top would show it
  const cells = (row, values) => values.forEach((v, i) => { if (row.cells[i].textContent !== v) row.cells[i].textContent = v })
  function table(body, rows) {
    while (body.rows.length <= rows.length) {
      const row = body.insertRow()
      row.setAttribute('role', 'row')
      for (let i = 0; i < 5; i++) row.insertCell().setAttribute('role', 'cell')
    }
    ;[...body.rows].slice(1).forEach((row, i) => {
      row.hidden = !rows[i]
      if (rows[i]) cells(row, rows[i])
    })
  }
  // a small screen shows the first three of the queue
  const narrow = matchMedia('(max-width: 619px)')
  const seconds = (s) => Math.max(0, s).toFixed(1) + 's'
  function top() {
    const { model, loading, running, waiting, slots } = queue
    const head = $('#head'), name = element('b', { textContent: loading ?? model })
    head.replaceChildren('Model  ', name, loading ? `  loading for ${seconds(now - (loadedAt - 3))}` : '  ready', `\nQueue  ${running.length}/${slots} slots busy · ${waiting.length} waiting`)
    table($('#running'), [...running].sort((a, b) => cars.get(a).bay - cars.get(b).bay).map((t) => [t.client.name, String(t.client.priority), t.model, seconds(now - cars.get(t).granted), `slot ${cars.get(t).bay + 1}`]))
    const room = narrow.matches ? 3 : 6, line = queue.line()
    table($('#waiting'), line.slice(0, line.length > room ? room - 1 : room).map((t) => [t.client.name, String(t.client.priority), t.model, seconds(now - cars.get(t).since), queue.why(t)])
      .concat(line.length > room ? [['', '', '', '', `and ${line.length - room + 1} more`]] : []))
    const sign = loading ? `loading ${loading}` : model
    if ($('#sign').textContent !== sign) $('#sign').textContent = sign
    $('#state').setAttribute('class', loading ? 'loading' : 'ready')
    for (const b of document.querySelectorAll('[data-ask]')) b.disabled = waiting.length >= FULL
  }

  function step(dt) {
    now += dt
    work()
    move(dt)
    draw()
    if (now - drawn >= 0.2 || now < drawn) {
      drawn = now
      top()
    }
  }

  let last = 0, seen = true
  function frame(t) {
    if (!playing || !seen || still.matches) { last = 0; return }
    step(last ? Math.min((t - last) / 1000, 0.05) : 0.016)
    last = t
    requestAnimationFrame(frame)
  }
  const run = () => { if (playing && seen && !still.matches && !last) requestAnimationFrame(frame) }
  setInterval(() => { if (playing && seen && still.matches && !document.hidden) step(0.5) }, 500)

  function play(on) {
    playing = on
    $('#pause').textContent = on ? 'Pause' : 'Play'
    run()
  }

  // start in the middle of a night with a benchmark, as the page shows it
  for (const [name, since] of [['bench', 6.1], ['bench', 8.6], ['bench', 2.6], ['bench', 5.8], ['chat', 7.1], ['editor', 8.9]]) {
    if (!cars.size) road.replaceChildren()
    const t = add(name, 'my-model', since)
    settle(true)
    if (t.granted) Object.assign(cars.get(t), { granted: since, ends: name === 'bench' && since < 7 ? 11.6 : 13.6, x: BAYS[cars.get(t).bay], y: DOCK })
  }
  let place = STOP
  for (const t of queue.line()) {
    cars.get(t).x = place
    place -= cars.get(t).client.length + GAP
  }
  draw()
  top()

  $('#controls').hidden = false
  for (const b of document.querySelectorAll('[data-ask]')) {
    b.addEventListener('click', () => {
      $('#said').setAttribute('aria-live', 'polite')
      busyUntil = now + 20
      const name = b.dataset.ask
      const t = add(name, name === 'chat' && $('#other').checked ? 'small-model' : 'my-model')
      if (!t.granted) say(`${clients[name].label} waits: ${queue.why(t)}`)
      settle()
      if (still.matches) step(0)
      play(true)
      top()
    })
  }
  $('#pause').addEventListener('click', () => play(!playing))
  new IntersectionObserver((entries) => { seen = entries.some((e) => e.isIntersecting); run() }).observe($('.hero'))
  document.addEventListener('visibilitychange', () => { last = 0; run() })
  still.addEventListener('change', run)
  if (!still.matches) play(true)
  else $('#pause').textContent = 'Play'
  // for tests: lets time pass without waiting for it
  window.pforte = { queue, pass: (s) => { for (let i = 0; i < s * 50; i++) step(0.02) } }
}

// --- the measurement ---------------------------------------------------------------

{
  const END = 24 // seconds
  const x = (s) => (s / END) * 100 + '%'
  const runs = {
    alone: [['1', 0, 4.12], ['2', 4.12, 8.76], ['3', 8.76, 13.27], ['4', 13.27, 17.52], ['5', 17.52, 22.0], ['editor', 22.0, 23.21]],
    pforte: [['1', 0, 4.09], ['editor', 4.09, 5.35], ['2', 5.35, 9.7], ['3', 9.7, 13.85], ['4', 13.85, 17.94], ['5', 17.94, 22.22]],
  }
  const asked = { 1: 0, 2: 0.03, 3: 0.06, 4: 0.09, 5: 0.12, editor: 1.16 }
  const tip = $('#tip'), chart = $('#chart')
  const show = (bar, [name, from, to]) => {
    tip.replaceChildren(element('b', { textContent: `${to.toFixed(1)} s` }), `${name === 'editor' ? 'Editor' : 'Benchmark ' + name}: asked at ${asked[name].toFixed(1)} s, begun at ${from.toFixed(1)} s`)
    tip.hidden = false
    const b = bar.getBoundingClientRect(), c = chart.getBoundingClientRect()
    tip.style.left = Math.max(0, Math.min(b.left - c.left, c.width - tip.offsetWidth)) + 'px'
    tip.style.top = b.top - c.top - tip.offsetHeight - 8 + 'px'
  }
  for (const svg of document.querySelectorAll('.lane')) {
    svg.replaceChildren(...[0, 5, 10, 15, 20].map((s) => shape('line', { class: 'grid', x1: x(s), x2: x(s), y1: 0, y2: 70 })))
    for (const part of runs[svg.dataset.run]) {
      const [name, from, to] = part
      const g = shape('svg', { x: x(from), width: x(to - from), height: 70, overflow: 'visible' })
      const bar = shape('rect', { class: name === 'editor' ? 'e' : 'b', x: 1, y: 8, width: '100%', height: 24, rx: 4, tabindex: 0, role: 'img', 'aria-label': `${name === 'editor' ? 'Editor' : 'Benchmark ' + name}: ${from.toFixed(1)} to ${to.toFixed(1)} seconds` })
      g.append(bar)
      if (name !== 'editor') g.append(shape('text', { class: 'in', x: '50%', y: 25 }, name))
      for (const event of ['pointerenter', 'focus']) bar.addEventListener(event, () => show(bar, part))
      for (const event of ['pointerleave', 'blur']) bar.addEventListener(event, () => { tip.hidden = true })
      svg.append(g)
      if (name === 'editor') {
        const waited = (to - asked.editor).toFixed(1) + ' s'
        svg.append(
          shape('line', { class: 'wait', x1: x(asked.editor), x2: x(to), y1: 48, y2: 48 }),
          shape('circle', { class: 'dot', cx: x(asked.editor), cy: 48, r: 5 }),
          shape('circle', { class: 'dot', cx: x(to), cy: 48, r: 5 }),
          to > 12 ? shape('text', { class: 'total', x: x(to), y: 69, 'text-anchor': 'end' }, `the editor waits ${waited}`) : shape('text', { class: 'total', x: x(to), dx: 14, y: 54 }, `the editor waits ${waited}`),
        )
      }
    }
  }
  $('.axis').append(...[0, 5, 10, 15, 20].map((s) => shape('text', { x: x(s), y: 18, class: s ? '' : 'first' }, s === 20 ? '20 s' : String(s))))
}

// --- copy buttons ---------------------------------------------------------------------

for (const pre of document.querySelectorAll('.steps pre')) {
  const button = element('button', { type: 'button', className: 'copy', textContent: 'Copy' })
  button.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(pre.textContent.trim() + '\n')
      button.textContent = 'Copied'
    } catch {
      getSelection().selectAllChildren(pre)
      button.textContent = 'Selected'
    }
    setTimeout(() => { button.textContent = 'Copy' }, 1600)
  })
  const box = element('div', { className: 'code' })
  pre.replaceWith(box)
  box.append(pre, button)
}

// --- the comparison, folded on a small screen -----------------------------------------

if (matchMedia('(max-width: 859px)').matches) $('#side').open = false
