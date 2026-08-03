// The Twitter card reuses the Open Graph image, so only the image itself is re-exported.
//
// `runtime` is declared here rather than re-exported. Next parses route segment config
// statically at build time and cannot follow a re-export, so re-exporting it fails the build
// outright rather than falling back to a default.
export const runtime = 'edge';

export { default, alt, size, contentType } from './opengraph-image';
