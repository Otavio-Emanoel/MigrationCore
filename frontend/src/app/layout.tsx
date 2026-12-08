import type { Metadata } from "next";
import { Inter, JetBrains_Mono } from "next/font/google";
import { AppHeader } from "@/components/AppHeader";
import "./globals.css";

const inter = Inter({
  subsets: ["latin"],
  variable: "--font-inter",
  display: "swap",
});

const jetbrainsMono = JetBrains_Mono({
  subsets: ["latin"],
  variable: "--font-jetbrains-mono",
  display: "swap",
});

export const metadata: Metadata = {
  title: "MigrationCore Control Plane",
  description:
    "Self-hosted differential parity validation and BYO-CLI self-healing control plane.",
};

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="en" className={`${inter.variable} ${jetbrainsMono.variable}`}>
      <body className="antialiased selection:bg-sky-500/30 selection:text-sky-100">
        <a href="#main-content" className="skip-link">
          Skip to main content
        </a>
        <div className="min-h-dvh flex flex-col">
          <AppHeader />
          <main
            id="main-content"
            tabIndex={-1}
            className="flex-1 w-full max-w-[1380px] mx-auto px-4 sm:px-6 lg:px-8 py-6 focus:outline-none"
          >
            {children}
          </main>
        </div>
      </body>
    </html>
  );
}
