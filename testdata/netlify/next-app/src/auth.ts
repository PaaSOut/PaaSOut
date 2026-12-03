import netlifyIdentity from "netlify-identity-widget"

export const login = () => netlifyIdentity.open()
export const previewURL = process.env.DEPLOY_PRIME_URL
export const avatar = (src: string) => `/.netlify/images?url=${encodeURIComponent(src)}&w=64`
