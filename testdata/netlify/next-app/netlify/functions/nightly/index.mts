export default async () => {
  console.log("nightly cleanup")
}

export const config = {
  schedule: "0 3 * * *",
}
