// The pictures of the home page drawn as one material: tubes of citrus, pills
// and clouds of glass. Each is one fragment shader on a canvas behind its
// section: the mark in the hero, a picture for each product, and the branches under
// the last words. What the page holds without this file (an SVG, boxes and lines) stays
// in it, and is what shows without WebGL or JavaScript.
//
// A picture is laid out in units; a cloud is about 118 of them wide. The page
// says where the units sit, so the HTML labels and the shader agree at any size.

const KIT = `
precision highp float;
uniform vec2 uRes;       // canvas, device pixels
uniform float uDpr, uT, uDark, uHome;
uniform float uSeed;     // where in the noise the dot field is taken from
uniform vec3 uPtr;       // pointer in CSS pixels, z = 1 while over the section

const vec3 CITRUS = vec3(.70, .90, .26);
const float TUBE = 11.;
// The direction in which a distance grows, which is where a skin faces.
#define GRAD(f, q) normalize(vec2(f(q + vec2(.6, 0.)) - f(q - vec2(.6, 0.)), f(q + vec2(0., .6)) - f(q - vec2(0., .6))) + 1e-5)

float h21(vec2 p){ p = fract(p * vec2(127.1, 311.7)); p += dot(p, p + 34.45); return fract(p.x * p.y); }
float vn(vec2 p){ vec2 i = floor(p), f = fract(p); f = f * f * (3. - 2. * f);
  return mix(mix(h21(i), h21(i + vec2(1, 0)), f.x), mix(h21(i + vec2(0, 1)), h21(i + vec2(1, 1)), f.x), f.y); }
float fbm(vec2 p){ return .55 * vn(p) + .3 * vn(p * 2.1 + 5.) + .15 * vn(p * 4.3 + 11.); }
float smin(float a, float b, float k){ float h = clamp(.5 + .5 * (b - a) / k, 0., 1.); return mix(b, a, h) - k * h * (1. - h); }
float seg(vec2 p, vec2 a, vec2 b){ vec2 pa = p - a, ba = b - a; return length(pa - ba * clamp(dot(pa, ba) / dot(ba, ba), 0., 1.)); }
// A quarter circle of radius r round c, in the quadrant s points to.
float arc(vec2 p, vec2 c, float r, vec2 s){ vec2 v = (p - c) * s; return (v.x >= 0. && v.y >= 0.) ? abs(length(v) - r) : 1e4; }
vec4 over(vec4 top, vec4 under){ return top + under * (1. - top.a); }

// A cloud round the origin: three lobes on a flat base, about 118 by 86.
float sdCloud(vec2 p){
  float d = length(p - vec2(-30., 8.)) - 26.;
  d = smin(d, length(p - vec2(-4., -12.)) - 34., 8.);
  d = smin(d, length(p - vec2(30., 4.)) - 29., 8.);
  vec2 b = abs(p - vec2(0., 20.)) - vec2(38., 1.);
  float box = length(max(b, 0.)) + min(max(b.x, b.y), 0.) - 20.;
  return smin(d, box, 6.);
}

// One light, up and to the left; y grows downward.
const vec3 L = vec3(-.42, -.60, .68);

// soft is 1 for a broad face that carries a label: it stays light enough to read on.
vec3 citrus(vec3 n, float h, float glow, float soft){
  float diff = max(dot(n, L), 0.);
  vec3 col = mix(mix(vec3(.20, .34, .02), vec3(.46, .68, .07), soft), mix(vec3(.58, .80, .10), vec3(.70, .90, .24), soft), smoothstep(.05, .95, diff));
  col = mix(col, vec3(.80, .96, .36), smoothstep(.55, 1., diff) * .7);
  // A soft box overhead, seen in the tube.
  col += vec3(.95, 1., .80) * smoothstep(.22, 0., abs(n.y + n.x * .35 + .5)) * .32 * h;
  col += vec3(1.) * pow(diff, 46.) * .75;
  col *= mix(mix(.50, .78, soft), 1., smoothstep(0., .55, h));
  col += vec3(.86, 1., .50) * glow;
  return col;
}

vec3 glass(vec3 n, float h, vec2 q){
  float diff = max(dot(n, L), 0.);
  float w = fbm(q * .018 + vec2(uT * .025, 0.));
  float fold = sin(n.x * 3.1 - n.y * 4.4 + w * 6.5 + uT * .09) * .5 + .5;
  float spec = pow(diff, 30.);
  float edge = 1. - h;
  vec3 col;
  if (uDark > .5) {
    float ch = smoothstep(.35, 1., fold);
    col = mix(vec3(.17, .185, .225), vec3(.60, .64, .72), ch * ch * edge + .16 * diff);
    col += vec3(.90, .94, 1.) * spec * .65;
    col += vec3(.60, .66, .76) * smoothstep(.25, 0., abs(n.y + .62)) * edge * .5;
    col = mix(col, CITRUS * .55, smoothstep(.62, .80, fbm(q * .013 + vec2(17., uT * .02))) * edge * .45);
    col *= mix(.72, 1., smoothstep(0., .35, h));
  } else {
    float ch = smoothstep(.12, .95, fold);
    col = mix(vec3(.985, .988, .995), mix(vec3(.60, .63, .70), vec3(.98, .985, .99), ch), edge);
    col += vec3(1.) * spec * .5;
    col = mix(col, vec3(.74, .88, .42), smoothstep(.64, .82, fbm(q * .013 + vec2(17., uT * .02))) * edge * .35);
    col *= mix(.80, 1., smoothstep(0., .30, h));
  }
  return col;
}

// The pieces every picture is made of. col is what is painted so far.

// A tube: d is the distance to its skin, g the direction away from its middle.
vec4 tube(vec4 col, float d, vec2 g, float px, float pulse){
  float x = clamp((d + TUBE) / TUBE, 0., 1.);
  float h = sqrt(1. - x * x);
  vec3 n = normalize(vec3(g * x, h + .06));
  float a = clamp(.5 - d / px * .5, 0., 1.);
  return over(vec4(citrus(n, h, pulse * .55 * h, 0.) * a, a), col);
}
// What a shape throws on the ground (d is taken from where the shadow falls),
// and the little of their color the tubes do.
vec4 shadow(vec4 col, float d){ return over(vec4(vec3(0.), smoothstep(20., -6., d) * (uDark > .5 ? .34 : .13)), col); }
vec4 halo(vec4 col, float d){
  float a = exp(-max(d, 0.) / 16.) * (uDark > .5 ? .16 : .07);
  return over(vec4((uDark > .5 ? CITRUS : vec3(.55, .78, .10)) * a, a), col);
}
// A hairline just inside the rim, as cut glass has.
vec3 rim(vec3 m, float d){
  return mix(m, uDark > .5 ? vec3(.80, .84, .92) : vec3(.60, .63, .70), smoothstep(1.1, 0., abs(-d - 2.2)) * (uDark > .5 ? .30 : .22));
}
// A glass pill with half size b, r from its middle.
float sdPill(vec2 r, vec2 b){ return seg(r, vec2(b.y - b.x, 0.), vec2(b.x - b.y, 0.)) - b.y; }
vec4 pill(vec4 col, vec2 r, vec2 b, vec2 q, float px){
  const vec2 e = vec2(.6, 0.);
  float d = sdPill(r, b);
  if (d >= px) return col;
  vec2 g = normalize(vec2(sdPill(r + e.xy, b) - sdPill(r - e.xy, b), sdPill(r + e.yx, b) - sdPill(r - e.yx, b)) + 1e-5);
  float x = 1. - clamp(-d / 12., 0., 1.);
  float h = sqrt(1. - x * x);
  vec3 n = normalize(vec3(g * x, h + .10));
  float a = clamp(.5 - d / px * .5, 0., 1.);
  return over(vec4(rim(glass(n, h, q), d) * a, a), col);
}
// A cloud of frosted glass, or in citrus the one that answers this page.
vec4 cloud(vec4 col, vec2 r, vec2 q, float px, bool home){
  const vec2 e = vec2(.6, 0.);
  if (!home && (abs(r.x) > 80. || abs(r.y) > 70.)) return col;
  float d = sdCloud(r);
  if (home) {
    float gl = exp(-max(d, 0.) / 20.) * (.26 + .08 * sin(uT * 1.3)) * (uDark > .5 ? 1. : .55);
    col = over(vec4(CITRUS * gl, gl), col);
  }
  if (d >= px) return col;
  vec2 g = normalize(vec2(sdCloud(r + e.xy) - sdCloud(r - e.xy), sdCloud(r + e.yx) - sdCloud(r - e.yx)) + 1e-5);
  float x = 1. - clamp(-d / 17., 0., 1.);
  float h = sqrt(1. - x * x);
  vec3 n = normalize(vec3(g * x, h + .12));
  vec3 m = home ? citrus(n, h, 0., 1.) : rim(glass(n, h, q), d);
  float a = clamp(.5 - d / px * .5, 0., 1.);
  return over(vec4(m * a, a), col);
}

// The dot field. A wave of citrus leaves the root now and then, as a deploy does.
// beside is how far the field may show at p: it keeps off the words.
vec4 dots(vec2 p, vec2 root, float s, float beside){
  const float cell = 15.;
  vec2 id = floor(p / cell), c = (id + .5) * cell;
  float patch_ = smoothstep(.40, .72, vn(id * .055 + vec2(uSeed, uT * .010)));
  float fine = vn(id * .33 + 9.);
  float rad = cell * (.05 + .26 * patch_ * fine);
  float near = uPtr.z * exp(-dot(c - uPtr.xy, c - uPtr.xy) / 12000.);
  rad += cell * .13 * near;
  float rr = length(c - root);
  float wave = pow(.5 + .5 * sin(rr * .020 / max(s, .4) - uT * 1.1), 40.) * smoothstep(900., 120., rr / max(s, .4));
  float lit = wave * smoothstep(.35, .7, fine) * smoothstep(.2, .6, patch_);
  rad += cell * .07 * lit;
  float a = smoothstep(rad + .7, rad - .7, length(p - c));
  float fade = smoothstep(0., 120., p.y) * smoothstep(0., 90., uRes.y / uDpr - p.y);
  float o = (uDark > .5 ? .32 : .38) * (.30 + .70 * patch_ + near) * beside * fade * a;
  vec3 col = uDark > .5 ? vec3(.74, .78, .82) : vec3(.34, .38, .46);
  float lo = mix(o, (uDark > .5 ? .9 : .85) * beside * fade * a, lit);
  col = mix(col, uDark > .5 ? CITRUS : vec3(.50, .74, .08), lit);
  return vec4(col * lo, lo);
}
`;

// The hero: the mark of the product, as liquid glass. It is LOGO in build.mjs,
// curve by curve, 17 units to one of its own; the dot field behind it is seen
// through it. It stands for no one product, so none that is added changes it.
const HERO = `
uniform vec4 uBox;       // the stage in CSS pixels: x, y, width, height
const float K = 17.;
vec2 mark(vec2 q){ return (q - vec2(280., 235.)) / K + vec2(15.6, 15.7); }
// The skin is never quite still.
vec2 skin(vec2 q){ return mark(q + 9. * (vec2(vn(q * .011 + vec2(uT * .22, 3.)), vn(q * .011 + vec2(7., uT * .19))) - .5)); }
// Two circles and the belt round them: the flat floor of the cloud, without a corner in it.
float belt(vec2 p, vec2 a, float ra, vec2 b, float rb){
  vec2 ab = b - a; float l = length(ab), k = (ra - rb) / l;
  vec2 u = ab / l, v = p - a;
  float x = dot(v, u), y = abs(v.x * u.y - v.y * u.x), c = sqrt(1. - k * k), t = x * c - y * k;
  if (t < 0.) return length(v) - ra;
  if (t > l * c) return length(p - b) - rb;
  return x * k + y * c - ra;
}
float sdBody(vec2 p){ return smin(belt(p, vec2(9.43, 19.), 6.5, vec2(22.92, 18.2), 7.3), length(p - vec2(16.69, 14.48)) - 8.6, 1.3); }
// Drops that leave it and come back: x, y, radius.
vec3 drop1(){ return vec3(27.6 + 1.5 * sin(uT * .37), 8.6 - 1.3 * sin(uT * .37), 1.25); }
vec3 drop2(){ return vec3(29.9 + 1.1 * sin(uT * .29 + 2.), 5.2 - .7 * sin(uT * .29 + 2.), .7); }
vec3 drop3(){ return vec3(3.6 - 1.2 * sin(uT * .31 + 1.), 9.9 - .9 * sin(uT * .31 + 1.), .95); }
float ball(vec2 p, vec3 c){ return length(p - c.xy) - c.z; }
float sdMark(vec2 q){
  vec2 p = skin(q);
  float d = smin(sdBody(p), ball(p, drop1()), 1.5);
  return smin(smin(d, ball(p, drop2()), 1.), ball(p, drop3()), 1.3) * K;
}
// How far in the glass is still curved: a drop is round to its middle.
float curve(vec2 q){
  vec2 p = skin(q); vec3 a = drop1(), b = drop2(), c = drop3();
  float da = ball(p, a), db = ball(p, b), dc = ball(p, c);
  float r = da < db ? (da < dc ? a.z : c.z) : (db < dc ? b.z : c.z);
  return mix(3.5, r, smoothstep(-.2, .5, sdBody(p))) * K;
}
float sdPrompt(vec2 q, float cursor){
  vec2 p = mark(q);
  float d = smin(seg(p, vec2(11.5, 14.5), vec2(15.5, 18.)), seg(p, vec2(15.5, 18.), vec2(11.5, 21.5)), .5);
  return ((cursor > .5 ? seg(p, vec2(17.5, 21.5), vec2(21.5, 21.5)) : d) - 1.2) * K;
}
vec2 gPrompt(vec2 q, float c){
  const vec2 e = vec2(.6, 0.);
  return normalize(vec2(sdPrompt(q + e.xy, c) - sdPrompt(q - e.xy, c), sdPrompt(q + e.yx, c) - sdPrompt(q - e.yx, c)) + 1e-5);
}
void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr;   // CSS pixels, y down
  float s = uBox.z / 560.;
  vec2 q = (p - uBox.xy) / s;                                      // the figure's units
  float px = 1. / (s * uDpr);                                      // one device pixel, in those units
  vec2 root = uBox.xy + vec2(280., 235.) * s;
  // Beside the copy the field stays faint. Where the copy runs full width
  // (the picture is below it), the field opens only round the picture.
  float beside = uBox.x > 240. ? mix(.10, 1., smoothstep(uBox.x - 150., uBox.x + 10., p.x)) : mix(.06, 1., smoothstep(uBox.y - 90., uBox.y + 40., p.y));
  vec4 col = dots(p, root, s, beside);

  if (q.x > -60. && q.x < 620. && q.y > -20. && q.y < 520.) {
    bool dark = uDark > .5;
    // On the ground: a shadow, and the green light the glass lets through.
    float dSh = sdBody(mark(q - vec2(12., 30.))) * K;
    col = over(vec4(vec3(0.), smoothstep(46., -30., dSh) * (dark ? .42 : .13)), col);
    float through = smoothstep(60., -60., sdBody(mark(q - vec2(18., 44.))) * K) * (dark ? .20 : .30);
    col = over(vec4(vec3(.62, .86, .16) * through, through), col);

    float d = sdMark(q);
    if (d < px) {
      vec2 g = GRAD(sdMark, q);
      float x = 1. - clamp(-d / curve(q), 0., 1.);
      float h = sqrt(1. - x * x);
      vec3 n = normalize(vec3(g * x, h + .05));

      // What is behind, bent at the edge, each color a little differently.
      vec2 bend = -g * x * x * x * 62. * s;
      vec3 paper = dark ? vec3(.055, .063, .086) : vec3(1.);
      vec4 a0 = dots(p + bend * .90, root, s, 1.), a1 = dots(p + bend, root, s, 1.), a2 = dots(p + bend * 1.12, root, s, 1.);
      vec3 back = vec3(a0.r + paper.r * (1. - a0.a), a1.g + paper.g * (1. - a1.a), a2.b + paper.b * (1. - a2.a));

      // Green glass: the more of it light crosses, the greener. A current moves in it.
      float flow = fbm(q * .0085 + vec2(uT * .05, -uT * .035) + n.xy * .5);
      float low = smoothstep(90., 380., q.y);
      float thick = .50 + .45 * h + .45 * low + .75 * (flow - .5);
      vec3 body = back * exp(-vec3(.47, .20, 1.80) * thick);
      if (dark) body = body * 1.4 + vec3(.47, .65, .08) * (.74 + .38 * smoothstep(.25, .80, flow)) * mix(.75, 1.1, low);
      // Light gathers in the floor of the glass, away from the lamp.
      body += vec3(.62, .80, .20) * pow(max(dot(n.xy, vec2(.50, .86)), 0.), 2.2) * (dark ? .50 : .42) * x;
      body = mix(body, body * vec3(.42, .56, .26), smoothstep(.80, 1., x) * (dark ? .35 : .62));

      // The lamp follows the pointer a little.
      vec2 to = uPtr.z * clamp((uPtr.xy - root) / (420. * s), -1., 1.);
      vec3 l = normalize(vec3(-.42 + to.x * .45, -.62 + to.y * .35, .66));
      float diff = max(dot(n, l), 0.);
      body += vec3(1.) * pow(diff, 60.) * .85;
      // A soft window in the upper curve, and thin light round the rim: bright toward the lamp, fainter across from it.
      body += vec3(.98, 1., .92) * smoothstep(.17, .0, abs(dot(n.xy, normalize(l.xy)) - .60)) * smoothstep(.05, .5, h) * .34;
      float face = dot(g, normalize(l.xy));
      float line = smoothstep(2.6, .2, abs(-d - 3.2));
      body += vec3(1.) * line * (pow(max(face, 0.), 1.6) * .95 + pow(max(-face, 0.), 2.4) * .55 + .08);

      // The prompt: ink set in the glass. The cursor comes and goes.
      for (int i = 0; i < 2; i++) {
        float c = float(i), dp = sdPrompt(q, c);
        float on = i == 0 ? 1. : mix(.16, 1., smoothstep(-.35, .15, sin(uT * 2.6 + 3.)));
        body *= 1. - .34 * on * smoothstep(13., -4., sdPrompt(q - vec2(4., 8.), c));
        if (dp < px) {
          float t = clamp((dp + 18.) / 18., 0., 1.), z = sqrt(1. - t * t);
          vec3 m = normalize(vec3(gPrompt(q, c) * t, z + .08));
          vec3 ink = vec3(.055, .065, .055) + vec3(.16, .22, .07) * pow(max(dot(m.xy, vec2(.5, .8)), 0.), 2.);
          ink += vec3(.92, 1., .84) * (pow(max(dot(m, l), 0.), 34.) * .75 + smoothstep(.16, 0., abs(dot(m, l) - .82)) * .10);
          body = mix(body, ink, clamp(.5 - dp / px * .5, 0., 1.) * on);
        }
      }
      float a = clamp(.5 - d / px * .5, 0., 1.);
      col = over(vec4(clamp(body, 0., 1.) * a, a), col);
    }
  }
  gl_FragColor = col * smoothstep(0., 84., uRes.y / uDpr - p.y);
}`;

// The path of a request, for Deploy: the app, the fixed entry, and from there to
// one of three clouds. The page lays out the words, and the picture follows them:
// along a wide page, down a narrow one (uTurn = 1, x and y change places).
const PATH = `
uniform float uS, uTurn, uFork;    // CSS pixels a unit; the turn; where the fork is
uniform vec4 uApp, uEntry;         // middle and half size, in units
uniform vec2 uC0, uC1, uC2;        // the clouds' middles
vec2 turn(vec2 v){ return uTurn > .5 ? v.yx : v; }
float sdTubes(vec2 at){
  const float R = 32.;
  vec2 q = turn(at), a = turn(uApp.xy), c0 = turn(uC0), c1 = turn(uC1), c2 = turn(uC2);
  float d = seg(q, vec2(uFork, c0.y + R), vec2(uFork, c2.y - R));
  d = min(d, arc(q, vec2(uFork + R, c0.y + R), R, vec2(-1., -1.)));
  d = min(d, arc(q, vec2(uFork + R, c2.y - R), R, vec2(-1., 1.)));
  d = min(d, seg(q, vec2(uFork + R, c0.y), c0));
  d = min(d, seg(q, vec2(uFork + R, c2.y), c2));
  return smin(d, seg(q, a, c1), 16.) - TUBE;
}
void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr;
  vec2 q = p / uS, size = uRes / uDpr;
  float px = 1. / (uS * uDpr);
  // The field keeps to the picture: off the words beside the clouds, or under them.
  float end = (uTurn > .5 ? uC1.y : uC1.x) * uS, at = uTurn > .5 ? p.y : p.x;
  float beside = smoothstep(end + 60. * uS, end - 40. * uS, at) * smoothstep(0., 70., p.x) * smoothstep(0., 40., size.x - p.x);
  vec4 col = dots(p, uEntry.xy * uS, uS, beside);

  const vec2 fall = vec2(5., 12.);
  vec2 f = q - fall;
  float dT = sdTubes(q);
  float dSh = min(sdTubes(f), min(sdPill(f - uApp.xy, uApp.zw), sdPill(f - uEntry.xy, uEntry.zw)));
  dSh = min(dSh, min(sdCloud(f - uC0), min(sdCloud(f - uC1), sdCloud(f - uC2))));
  col = halo(shadow(col, dSh), dT);
  // Light runs the way a request does.
  if (dT < px) {
    vec2 r = turn(q) - turn(uApp.xy);
    float pulse = pow(.5 + .5 * sin((r.x + abs(r.y)) * .034 - uT * 1.9), 22.);
    col = tube(col, dT, GRAD(sdTubes, q), px, pulse);
  }
  col = pill(col, q - uApp.xy, uApp.zw, q, px);
  col = pill(col, q - uEntry.xy, uEntry.zw, q, px);
  col = cloud(col, q - uC0, q, px, abs(uHome - 0.) < .5);
  col = cloud(col, q - uC1, q, px, abs(uHome - 1.) < .5);
  gl_FragColor = cloud(col, q - uC2, q, px, abs(uHome - 2.) < .5);
}`;

// For the pictures of Farm and Watch: flat glass, and marks on beads.
const PARTS = `
float sdBox(vec2 r, vec2 b, float k){ vec2 v = abs(r) - b + k; return length(max(v, 0.)) + min(max(v.x, v.y), 0.) - k; }
vec2 gBox(vec2 r, vec2 b, float k){ vec2 v = abs(r) - b + k, g = v.x > 0. && v.y > 0. ? normalize(v) : v.x > v.y ? vec2(1., 0.) : vec2(0., 1.); return g * vec2(r.x < 0. ? -1. : 1., r.y < 0. ? -1. : 1.); }
float ink(float d, float px){ return clamp(.5 - d / px * .5, 0., 1.); }
float sdCheck(vec2 v){ return min(seg(v, vec2(-.40, .04), vec2(-.10, .34)), seg(v, vec2(-.10, .34), vec2(.42, -.30))) - .10; }
float sdCross(vec2 v){ return min(seg(v, vec2(-.28), vec2(.28)), seg(v, vec2(-.28, .28), vec2(.28, -.28))) - .10; }
float sdBell(vec2 v){
  float d = length(v - vec2(0., -.12)) - .29;
  d = min(d, sdBox(v - vec2(0., .06), vec2(.29, .18), .04));
  d = min(d, seg(v, vec2(-.40, .27), vec2(.40, .27)) - .06);
  return min(d, length(v - vec2(0., .43)) - .10);
}
// The color of citrus when something is wrong.
vec3 amber(vec3 m){ return vec3(max(m.r, m.g) * 1.05, m.g * .60, m.b * .30); }
// A bead of size k with a mark in it: 0 a check, 1 a cross, 2 a bell.
vec4 bead(vec4 col, vec2 r, float k, float mark, float glow, float px){
  if (k < .02) return col;
  float d = length(r) - 13. * k, bad = step(.5, mark);
  float gl = exp(-max(d, 0.) / 8.) * (.16 + .5 * glow) * k;
  col = over(vec4(mix(CITRUS, amber(CITRUS), bad) * gl, gl), col);
  if (d >= px) return col;
  vec2 v = r / (13. * k);
  float h = sqrt(max(1. - dot(v, v), 0.));
  vec3 m = citrus(normalize(vec3(v, h + .25)), h, glow * .25, 1.);
  m = mix(m, amber(m), bad);
  float t = mark < .5 ? sdCheck(v) : mark < 1.5 ? sdCross(v) : sdBell(v);
  m = mix(m, vec3(.07, .09, .03), ink(t * 13. * k, px));
  float a = ink(d, px);
  return over(vec4(m * a, a), col);
}
`;

// Farm: a key of glass for each test on each device. They fill one after the
// other, as nshc farm runs them: device by device, and longer on a machine in
// the cloud than on this one. uCell is the middle of the first key and half a
// key, uStep from one device to the next and from one test to the next.
const MATRIX = PARTS + `
uniform float uS, uTurn;
uniform vec4 uCell;
uniform vec2 uStep;
const float TURN = 13.;           // seconds a round
float now(){ return mod(uT + 7.5, TURN); }
float starts(vec2 id){ float n = id.x * 3. + id.y; return .3 + min(n, 12.) * .26 + max(n - 12., 0.) * .78; }
float takes(vec2 id){ return id.x < 3.5 ? .30 : .95; }
vec2 at(vec2 id){ return uCell.xy + (uTurn > .5 ? id.yx : id) * uStep; }
vec2 near_(vec2 q){ vec2 v = floor((q - uCell.xy) / uStep + .5); if (uTurn > .5) v = v.yx; return clamp(v, vec2(0.), vec2(6., 2.)); }
void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr, q = p / uS;
  float px = 1. / (uS * uDpr), t = now();
  // The field opens behind the keys and stays off the names.
  float beside = smoothstep(uCell.x - uCell.z - 30., uCell.x - uCell.z + 20., q.x) * smoothstep(uRes.x / uDpr, uRes.x / uDpr - 40., p.x) * smoothstep(uCell.y - uCell.w - 8., uCell.y - uCell.w + 26., q.y);
  vec4 col = dots(p, at(vec2(3., 1.)) * uS, uS, beside);

  vec2 f = q - vec2(4., 9.);
  col = mix(col, shadow(col, sdBox(f - at(near_(f)), uCell.zw, 15.)), smoothstep(uRes.x / uDpr, uRes.x / uDpr - 14., p.x));
  vec2 id = near_(q), r = q - at(id), b = uCell.zw;
  float d = sdBox(r, b, 15.);
  // Everything drains together before the next round.
  float out_ = smoothstep(TURN - .9, TURN - .1, t);
  float age = t - starts(id) - takes(id);
  float k = clamp((t - starts(id)) / takes(id), 0., 1.) * (1. - out_);
  float lit = smoothstep(.0, .25, age) * (1. - out_), flash = exp(-max(age, 0.) * 2.6) * step(0., age);
  float gl = exp(-max(d, 0.) / 9.) * (.10 * lit + .55 * flash) * (uDark > .5 ? 1. : .7);
  col = over(vec4(CITRUS * gl, gl), col);
  if (d < px) {
    vec2 g = gBox(r, b, 15.);
    float x = 1. - clamp(-d / 13., 0., 1.), h = sqrt(1. - x * x);
    vec3 nrm = normalize(vec3(g * x, h + .10));
    vec3 m = rim(glass(nrm, h, q), d);
    if (k > 0.) {
      // The surface of what is poured in swings until the key is full.
      float swing = (1. - smoothstep(.85, 1., k)) * 3.2;
      float top = mix(b.y + 5., -b.y - 5., k) + swing * (sin(r.x * .085 + uT * 5.) + .5 * sin(r.x * .16 - uT * 3.4));
      vec3 full = citrus(nrm, h, flash * .35, 1.);
      m = mix(m, full, ink(top - r.y, px));
      m += vec3(.85, 1., .55) * smoothstep(3., 0., abs(r.y - top - 1.5)) * .35 * step(k, .995) * step(top, r.y + 3.);
    }
    if (lit > 0.) {
      float s = 19. * (lit + .35 * flash * smoothstep(0., .2, age));
      m = mix(m, vec3(.08, .11, .03), ink(sdCheck(r / s) * s, px) * lit);
    }
    float a = ink(d, px);
    col = over(vec4(m * a, a), col);
  }
  gl_FragColor = col;
}`;

// Watch: a screen of glass with one check after another coming in from the
// right, and a gauge for each thing asked. A gauge fills until the next check.
// Now and then two checks in a row fail: the line turns, and the bell goes.
const SCOPE = PARTS + `
uniform float uS;
uniform vec4 uBox;                // the screen: middle and half size
uniform vec3 uG0, uG1, uG2;       // the gauges: middle and radius
const float EACH = 1.7, D = 66., ROUND = 15.;   // seconds and units a check, checks a round
float clock(){ return uT + 17.1; }
// How wrong things are at x along the line, which has no end; and its height.
float wrong(float w){ float k = mod(w / D, ROUND); return smoothstep(8.45, 9., k) * (1. - smoothstep(10.1, 10.75, k)); }
float high(float w){ return 26. * (vn(vec2(w * .017, 3.)) - .5) + 9. * sin(w * .045) + 30. - 82. * wrong(w); }
vec4 gauge(vec4 col, vec2 r, float R, float part, float bad, vec2 q, float px){
  float d = abs(length(r) - R) - 8.;
  col = shadow(col, abs(length(r - vec2(4., 9.)) - R) - 8.);
  if (d > 24.) return col;
  // From the top, clockwise.
  float turn = fract(atan(r.x, -r.y) / 6.2832 + 1.), lit = smoothstep(.004, -.004, turn - part);
  float gl = exp(-max(d, 0.) / 8.) * .14 * lit * smoothstep(0., .06, turn);
  col = over(vec4(mix(CITRUS, amber(CITRUS), bad) * gl, gl), col);
  if (d >= px) return col;
  float x = clamp(d / 8. + 1., 0., 1.), h = sqrt(1. - x * x);
  vec2 g = normalize(r + 1e-4) * (length(r) > R ? 1. : -1.);
  vec3 n = normalize(vec3(g * x, h + .08));
  vec3 c = citrus(n, h, exp(-abs(turn - part) * 26.) * .5 * step(part, .985), .35);
  vec3 m = mix(rim(glass(n, h, q), d), mix(c, amber(c), bad), lit);
  float a = ink(d, px);
  return over(vec4(m * a, a), col);
}
void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr, q = p / uS, size = uRes / uDpr;
  float px = 1. / (uS * uDpr);
  bool dark = uDark > .5;
  // The field stays round the screen, off the words by the gauges.
  vec2 off = max(abs(q - uBox.xy) - uBox.zw, 0.);
  vec4 col = dots(p, uBox.xy * uS, uS, smoothstep(46., 8., length(off)) * smoothstep(0., 16., p.x) * smoothstep(0., 16., size.x - p.x));

  // The screen.
  vec2 r = q - uBox.xy, b = uBox.zw;
  col = shadow(col, sdBox(r - vec2(5., 13.), b, 26.));
  float d = sdBox(r, b, 26.);
  float t = clock() / EACH, w1 = t * D;                       // the newest point of the line
  float xn = b.x - 46., w = r.x - xn + w1;
  if (d < px) {
    float x = 1. - clamp(-d / 13., 0., 1.), h = sqrt(1. - x * x);
    vec3 m = rim(glass(normalize(vec3(gBox(r, b, 26.) * x, h + .10)), h, q), d);
    float in_ = sdBox(r, b - 13., 15.);
    vec3 scr = dark ? vec3(.060, .070, .092) : vec3(.955, .965, .978);
    scr *= 1. - (dark ? .35 : .08) * smoothstep(-9., 0., in_ + r.y * .02);
    // Its grid: levels that stay, and a line for each check that moves with it.
    float gy = abs(mod(r.y + 22., 44.) - 22.) - .5, gx = abs(mod(w + D * .5, D) - D * .5) - .5;
    scr = mix(scr, dark ? vec3(.55, .60, .68) : vec3(.45, .50, .58), max(ink(gy, px), ink(gx, px)) * (dark ? .16 : .15));
    m = mix(m, scr, ink(in_, px));
    float a = ink(d, px);
    col = over(vec4(m * a, a), col);

    if (in_ < 0.) {
      float edge = smoothstep(-b.x + 14., -b.x + 70., r.x);    // the past fades out
      // The line: a tube up to the newest point.
      const float R = 7.5;
      float y = high(w), sl = (high(w + 1.) - high(w - 1.)) * .5;
      float dc = abs(r.y - y) / sqrt(1. + sl * sl);
      vec2 g = normalize(vec2(-sl, 1.)) * (r.y > y ? 1. : -1.);
      vec2 head = vec2(xn, high(w1));
      if (r.x > xn) { dc = length(r - head); g = normalize(r - head + 1e-4); }
      float bad = r.x > xn ? wrong(w1) : wrong(w), dl = dc - R;
      vec3 hue = mix(dark ? CITRUS : vec3(.55, .78, .10), amber(CITRUS), bad);
      // What it lights below it, as an area under a chart.
      if (r.x < xn && r.y > y) { float u = exp(-(r.y - y) / 46.) * (dark ? .26 : .20) * edge * ink(in_, px); col = over(vec4(hue * u, u), col); }
      // Beside a steep stretch dc is too short, so its glow goes by the points around.
      float da = 1e4;
      for (int i = -3; i <= 3; i++) { float o = float(i) * 9.; if (r.x + o <= xn) da = min(da, length(vec2(o, r.y - high(w + o)))); }
      float gl = exp(-max(max(dl, da - R - 5.), 0.) / 9.) * (dark ? .22 : .10) * edge;
      col = over(vec4(hue * gl, gl), col);
      if (dl < px) {
        float x2 = clamp(dl / R + 1., 0., 1.), h2 = sqrt(1. - x2 * x2);
        vec3 c = citrus(normalize(vec3(g * x2, h2 + .06)), h2, exp(-abs(r.x - xn) / 26.) * .5, .25);
        float k = ink(dl, px) * edge;
        col = over(vec4(mix(c, amber(c), bad) * k, k), col);
      }
      // The checks on it, and the bell over the second that failed.
      float n0 = floor(w / D + .5);
      for (int i = -1; i <= 1; i++) {
        float n = n0 + float(i), old = (t - n) * EACH;
        if (old < 0.) continue;
        vec2 c = vec2(n * D - w1 + xn, high(n * D));
        float ord = mod(n, ROUND), fail = step(8.5, ord) * step(ord, 10.5);
        float pop = smoothstep(0., .22, old) * (1. + .35 * exp(-old * 5.)), vis = smoothstep(-b.x + 26., -b.x + 60., c.x);
        col = bead(col, r - c, .92 * pop * vis, fail, exp(-old * 2.4), px);
        if (ord > 9.5 && ord < 10.5) {
          float o2 = old - .45;
          if (o2 > 0.) {
            vec2 v = r - c - vec2(33., -20. );
            float wave = abs(length(v) - 16. - fract(o2 * .8) * 26.) - .9;
            float ring = ink(wave, px) * (1. - fract(o2 * .8)) * .6 * step(o2, 5.) * vis;
            col = over(vec4(amber(CITRUS) * ring, ring), col);
            float sway = sin(o2 * 17.) * .32 * exp(-o2 * .7);
            v = mat2(cos(sway), -sin(sway), sin(sway), cos(sway)) * v;
            col = bead(col, v, 1.25 * smoothstep(0., .2, o2) * vis, 2., .5 * exp(-o2 * .6), px);
          }
        }
      }
    }
  }
  float part = fract(t), last = mod(floor(t), ROUND), bad = step(8.5, last) * step(last, 10.5);
  col = gauge(col, q - uG0.xy, uG0.z, part, bad, q, px);
  col = gauge(col, q - uG1.xy, uG1.z, part, 0., q, px);
  gl_FragColor = gauge(col, q - uG2.xy, uG2.z, part, 0., q, px);
}`;

// Under the last words: one trunk, three branches, into the ground.
const GROUND = `
uniform vec4 uBox;
float sdTubes(vec2 q){
  float d = seg(q, vec2(150., 52.), vec2(410., 52.));
  d = min(d, arc(q, vec2(150., 82.), 30., vec2(-1., -1.)));
  d = min(d, arc(q, vec2(410., 82.), 30., vec2(1., -1.)));
  d = min(d, seg(q, vec2(120., 82.), vec2(120., 3000.)));
  d = min(d, seg(q, vec2(440., 82.), vec2(440., 3000.)));
  return smin(d, seg(q, vec2(280., 8.), vec2(280., 3000.)), 16.) - TUBE;
}
void main(){
  vec2 p = vec2(gl_FragCoord.x, uRes.y - gl_FragCoord.y) / uDpr;
  float s = uBox.z / 560.;
  vec2 q = (p - uBox.xy) / s;
  float px = 1. / (s * uDpr);
  vec4 col = dots(p, uBox.xy + vec2(280., 8.) * s, s, smoothstep(uBox.y - 60., uBox.y + 60., p.y));
  float dT = sdTubes(q);
  col = halo(shadow(col, sdTubes(q - vec2(5., 12.))), dT);
  if (dT < px) {
    float pulse = pow(.5 + .5 * sin((q.y + abs(q.x - 280.)) * .034 - uT * 1.9), 22.);
    col = tube(col, dT, GRAD(sdTubes, q), px, pulse);
  }
  gl_FragColor = col * smoothstep(0., 84., uRes.y / uDpr - p.y);
}`;

const VERT = 'attribute vec2 a; void main(){ gl_Position = vec4(a, 0., 1.); }';

// Puts a canvas behind host and draws frag on it while it is in view. set(put,
// at) runs before each frame: put(name, ...numbers) sets a uniform, at(element)
// is that element's box from the canvas's corner. homes is the element whose
// data-home names the cloud that answers this page, and order the clouds.
function scene(host, frag, homes, order, set) {
  const canvas = document.createElement('canvas');
  canvas.className = 'gl';
  canvas.setAttribute('aria-hidden', 'true');
  const gl = canvas.getContext('webgl', { alpha: true, premultipliedAlpha: true, antialias: false });
  if (!gl) return false;
  const compile = (type, src) => {
    const sh = gl.createShader(type);
    gl.shaderSource(sh, src);
    gl.compileShader(sh);
    return gl.getShaderParameter(sh, gl.COMPILE_STATUS) ? sh : null;
  };
  const vs = compile(gl.VERTEX_SHADER, VERT), fs = compile(gl.FRAGMENT_SHADER, KIT + frag);
  if (!vs || !fs) return false;
  const prog = gl.createProgram();
  gl.attachShader(prog, vs);
  gl.attachShader(prog, fs);
  gl.linkProgram(prog);
  if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) return false;
  gl.useProgram(prog);
  gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer());
  gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 3, -1, -1, 3]), gl.STATIC_DRAW);
  const a = gl.getAttribLocation(prog, 'a');
  gl.enableVertexAttribArray(a);
  gl.vertexAttribPointer(a, 2, gl.FLOAT, false, 0, 0);
  const where = {};
  const put = (name, ...v) => {
    where[name] ??= gl.getUniformLocation(prog, name);
    gl[`uniform${v.length}f`](where[name], ...v);
  };

  host.prepend(canvas);

  const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
  const ptr = [0, 0, 0];
  let dpr = 1, seen = false, queued = 0;
  const t0 = performance.now();

  const draw = () => {
    queued = 0;
    const o = canvas.getBoundingClientRect();
    gl.viewport(0, 0, canvas.width, canvas.height);
    put('uRes', canvas.width, canvas.height);
    put('uDpr', dpr);
    put('uT', still ? 4 : (performance.now() - t0) / 1000);
    put('uDark', document.documentElement.classList.contains('light') ? 0 : 1);
    put('uHome', order.indexOf(homes?.dataset.home));
    put('uPtr', ...ptr);
    set(put, (el) => {
      const r = el.getBoundingClientRect();
      return { x: r.left - o.left, y: r.top - o.top, w: r.width, h: r.height };
    });
    gl.drawArrays(gl.TRIANGLES, 0, 3);
    if (!still && seen) ask();
  };
  const ask = () => { if (!queued) queued = requestAnimationFrame(draw); };
  const size = () => {
    dpr = Math.min(devicePixelRatio || 1, 2);
    canvas.width = Math.max(1, Math.round(canvas.clientWidth * dpr));
    canvas.height = Math.max(1, Math.round(canvas.clientHeight * dpr));
    ask();
  };

  new ResizeObserver(size).observe(canvas);
  new IntersectionObserver(([en]) => { seen = en.isIntersecting; if (seen) ask(); }).observe(canvas);
  new MutationObserver(ask).observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  if (homes) new MutationObserver(ask).observe(homes, { attributes: true, attributeFilter: ['data-home'] });
  host.addEventListener('pointermove', (ev) => {
    const r = canvas.getBoundingClientRect();
    ptr[0] = ev.clientX - r.left; ptr[1] = ev.clientY - r.top; ptr[2] = 1;
    ask();
  });
  host.addEventListener('pointerleave', () => { ptr[2] = 0; ask(); });
  return true;
}

// Each picture takes the place of the plain one only once it can be drawn.
function picture(el, name, ...rest) {
  try { if (el && scene(...rest)) el.classList.add(name); } catch {}
}
const box = (put, { x, y, w, h }, seed) => { put('uBox', x, y, w, h); put('uSeed', seed); };

const logo = document.querySelector('[data-mark]');
picture(logo, 'mark--gl', logo?.closest('.hero'), HERO, null, [], (put, at) => box(put, at(logo), 2));

const path = document.querySelector('[data-path]');
if (path) {
  const [app, entry] = path.querySelectorAll(':scope > .path__node');
  const fork = path.querySelector('.path__link--fork');
  const names = [...path.querySelectorAll('.path__ends b')];
  picture(path, 'path--gl', path, PATH, path, ['cf', 'aws', 'docker'], (put, at) => {
    const a = at(app), e = at(entry), f = at(fork), c = names.map(at);
    const s = c[0].w / 124, down = e.y >= a.y + a.h;
    const mid = (r) => [(r.x + r.w / 2) / s, (r.y + r.h / 2) / s];
    put('uS', s);
    put('uSeed', 2);
    put('uTurn', down ? 1 : 0);
    put('uFork', (down ? f.y + f.h * 0.42 : f.x + f.w * 0.42) / s);
    put('uApp', ...mid(a), a.w / 2 / s, a.h / 2 / s);
    put('uEntry', ...mid(e), e.w / 2 / s, e.h / 2 / s);
    // A cloud's lobes reach a little further right and up than its middle.
    c.forEach((r, i) => { const [x, y] = mid(r); put(`uC${i}`, x - 1.5, y + 2.5); });
  });
}

const matrix = document.querySelector('[data-matrix]');
if (matrix) {
  const key = (d, t) => matrix.querySelector(`[data-key="${d}.${t}"]`);
  const [first, right, below] = [key(0, 0), key(1, 0), key(0, 1)];
  picture(matrix, 'matrix--gl', matrix, MATRIX, null, [], (put, at) => {
    const a = at(first), d = at(right), t = at(below), s = a.h / 62, turned = t.x > a.x + 1;
    put('uS', s);
    put('uSeed', 5);
    put('uTurn', turned ? 1 : 0);
    put('uCell', (a.x + a.w / 2) / s, (a.y + a.h / 2) / s, a.w / 2 / s, a.h / 2 / s);
    put('uStep', ((turned ? t.x : d.x) - a.x) / s, ((turned ? d.y : t.y) - a.y) / s);
  });
}

const scope = document.querySelector('[data-scope]');
if (scope) {
  const screen = scope.querySelector('.scope__screen'), gauges = [...scope.querySelectorAll('b')];
  picture(scope, 'scope--gl', scope, SCOPE, null, [], (put, at) => {
    const a = at(screen), s = Math.min(1.15, a.h / 250);
    put('uS', s);
    put('uSeed', 11);
    put('uBox', (a.x + a.w / 2) / s, (a.y + a.h / 2) / s, a.w / 2 / s, a.h / 2 / s);
    gauges.forEach((g, i) => { const r = at(g); put(`uG${i}`, (r.x + r.w / 2) / s, (r.y + r.h / 2) / s, r.w / 2 / s - 8); });
  });
}

// This seed has dots on both sides of the trunk; most have them on one.
const ground = document.querySelector('[data-ground]');
picture(ground, 'ground--gl', ground, GROUND, null, [], (put, at) => box(put, at(ground.querySelector('.closing__tree')), 39));
