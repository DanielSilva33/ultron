const ITEM_SLUG = /^[a-z0-9][a-z0-9._-]{0,63}$/;

/**
 * The project name the board takes, or null when it has none. Runs keep the
 * folder's case ("Demo-App") and use "_other" for work outside every project;
 * items are lower case only, and the brain answers 400 to anything else.
 */
export function itemSlug(slug: string): string | null {
  const s = slug.toLowerCase();
  return ITEM_SLUG.test(s) ? s : null;
}

/** The brain's slug for sessions outside every project folder. Addresses and requests keep it. */
export const OTHER = "_other";

/** A project's name on the screen. */
export const projectName = (slug: string): string => (slug === OTHER ? "Outside projects" : slug);
