// Databases shop and analytics, run as the root user with mongosh. Rerun-safe.
const shop = db.getSiblingDB('shop')
shop.dropDatabase()
shop.customers.insertMany([
  { _id: 1, name: 'Ana Silva', email: 'ana@example.com', country: 'BR', active: true, balance: 120.5, created_at: new Date('2026-01-02T10:00:00Z') },
  { _id: 2, name: 'Bruno Smith', email: 'bruno@example.com', country: 'US', active: true, balance: 0, created_at: new Date('2026-01-03T11:30:00Z') },
  { _id: 3, name: 'Carla Muller', email: 'carla@example.com', country: 'DE', active: true, balance: 87.25, created_at: new Date('2026-01-04T09:15:00Z') },
  { _id: 4, name: 'Diego Tanaka', email: 'diego@example.com', country: 'JP', active: true, balance: 300, created_at: new Date('2026-01-05T14:45:00Z') },
  { _id: 5, name: 'Elena Costa', email: 'elena@example.com', country: 'BR', active: false, balance: 12.1, created_at: new Date('2026-01-06T08:00:00Z') },
])
shop.orders.insertMany([
  { _id: 101, customer_id: 1, status: 'paid', total_cents: 4590, items: ['book', 'pen'], placed_on: new Date('2026-03-01') },
  { _id: 102, customer_id: 2, status: 'pending', total_cents: 1250, items: ['mug'], placed_on: new Date('2026-03-02') },
  { _id: 103, customer_id: 1, status: 'shipped', total_cents: 9900, items: ['lamp', 'desk', 'chair', 'rug'], gift: true, placed_on: new Date('2026-03-03') },
  { _id: 104, customer_id: 3, status: 'refunded', total_cents: 3000, items: [], placed_on: new Date('2026-03-04') },
])
shop.products.insertMany([
  { _id: 'book', price_cents: 2500, tags: ['paper'], stock: { warehouse: 'gru', units: 12 } },
  { _id: 'mug', price_cents: 1250, tags: ['kitchen'], stock: { warehouse: 'fra', units: 0 } },
])

const analytics = db.getSiblingDB('analytics')
analytics.dropDatabase()
analytics.events.insertMany([
  { _id: 1, name: 'signup', payload: { customer_id: 1 }, happened_at: new Date('2026-01-02T10:00:00Z') },
  { _id: 2, name: 'login', payload: { customer_id: 1, mfa: true }, happened_at: new Date('2026-01-02T10:05:00Z') },
  { _id: 3, name: 'checkout', payload: { order_id: 101 }, happened_at: new Date('2026-03-01T12:00:00Z') },
])
analytics.sessions.insertMany([
  { _id: 'a1', customer_id: 1, pages: 7, device: 'mobile' },
  { _id: 'a2', customer_id: 2, pages: 2, device: 'desktop' },
])
