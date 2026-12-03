export default async (request: Request, context: { geo: { country?: { code?: string } } }) =>
  new Response(context.geo.country?.code ?? "unknown")
