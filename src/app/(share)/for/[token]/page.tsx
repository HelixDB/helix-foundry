import { cache } from "react";
import type { Metadata } from "next";
import { connection } from "next/server";
import { readPreparedSetup } from "@/server/prepared-setup";
import { PreparedSetupPage } from "./client";

// /for/<token>: a setup Helix prepared for a company, for anyone who has its
// link (src/shared/prepared-setup.ts). Read on the server, so it shows at
// once and a message that links it previews its company.
const read = cache(readPreparedSetup);

type Props = { params: Promise<{ token: string }> };

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  await connection();
  const found = await read((await params).token);
  if (found.kind !== "found") return { title: "Helix Foundry" };
  const title = `${found.setup.companyName} on Helix Foundry`,
    description = found.setup.lead;
  return { title, description, openGraph: { title, description } };
}

export default async function Page({ params }: Props) {
  await connection();
  const { token } = await params;
  return <PreparedSetupPage token={token} read={await read(token)} />;
}
