import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "learn-goose",
  description:
    "Learn how goose's Rust agent engine really works by re-implementing it in Go, one mechanism per chapter, each paired with the upstream Rust source.",
};

export default function RootLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  return (
    <html lang="zh">
      <body>{children}</body>
    </html>
  );
}
