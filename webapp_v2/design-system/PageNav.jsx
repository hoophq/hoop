import { useEffect, useState } from "react";
import { Stack, Text, UnstyledButton } from "@mantine/core";
import classes from "./design-system.module.css";

// "On this page": the page's Sections and SubSections, read from the DOM
// (data-toc, set by parts/Section), so a new section shows here with no list
// to keep. A click scrolls to it and puts it in the URL (#page/section); the
// section in view is marked as you scroll, and only its subsections unfold.
// A smooth scroll, unless the reader asks for reduced motion.
const scrollBehavior = () =>
  window.matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth";

export default function PageNav({ page }) {
  const [items, setItems] = useState([]);
  const [active, setActive] = useState(null);

  // Read the headings on the frame after the page renders, once it is laid
  // out.
  useEffect(() => {
    const frame = requestAnimationFrame(() => {
      setItems(
        [...document.querySelectorAll("[data-toc]")].map((el) => ({
          id: el.id,
          title: el.dataset.tocTitle,
          level: Number(el.dataset.toc),
          section: el.closest('[data-toc="1"]')?.id,
        })),
      );
      const target = window.location.hash.split("/")[1];
      // Another page opens at its top, unless the link names a section.
      const section = target && document.getElementById(target);
      if (section) section.scrollIntoView();
      else window.scrollTo(0, 0);
    });
    return () => cancelAnimationFrame(frame);
  }, [page]);

  // A link to another section of this page changes only the hash: App keeps
  // the page, so scroll here.
  useEffect(() => {
    const onHash = () => {
      const [hashPage, target] = window.location.hash.replace("#", "").split("/");
      if (hashPage === page && target) document.getElementById(target)?.scrollIntoView({ behavior: scrollBehavior() });
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [page]);

  // The section in view: the last heading above the top quarter of the window.
  useEffect(() => {
    if (!items.length) return undefined;
    let frame = 0;
    const onScroll = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const line = window.innerHeight / 4;
        let current = items[0].id;
        for (const item of items) {
          const el = document.getElementById(item.id);
          if (el && el.getBoundingClientRect().top <= line) current = item.id;
        }
        setActive(current);
      });
    };
    onScroll();
    window.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      cancelAnimationFrame(frame);
      window.removeEventListener("scroll", onScroll);
    };
  }, [items]);

  const activeSection = items.find((item) => item.id === active)?.section;

  const go = (id) => {
    window.history.replaceState(null, "", `#${page}/${id}`);
    document.getElementById(id)?.scrollIntoView({ behavior: scrollBehavior() });
  };

  return (
    <Stack
      gap={0}
      component="nav"
      aria-label="On this page"
      className={classes.pageNav}
    >
      <Text className={classes.controlLabel}>On this page</Text>
      {items.map((item) => {
        // Subsections of other sections stay mounted but folded, so they
        // fold and unfold with a transition instead of popping.
        const folded = item.level === 2 && item.section !== activeSection;
        return (
          <UnstyledButton
            key={item.id}
            className={classes.pageNavItem}
            data-level={item.level}
            data-folded={folded || undefined}
            tabIndex={folded ? -1 : undefined}
            aria-hidden={folded || undefined}
            data-active={active === item.id || undefined}
            data-current-section={
              (item.level === 1 && item.id === activeSection) || undefined
            }
            aria-current={active === item.id ? "location" : undefined}
            onClick={() => go(item.id)}
          >
            {item.title}
          </UnstyledButton>
        );
      })}
    </Stack>
  );
}
