const cheer = document.querySelector("#cheer");
const mascot = cheer.querySelector("canvas");

{
  const colors = {
    K: "#251c23", k: "#4d3640", a: "#898294", b: "#b2b0bf", c: "#dbdce2",
    d: "#fffdf2", h: "#ffd07a", i: "#fff1c1", j: "#ffe19b", o: "#e88937",
    p: "#bb5323", r: "#f55727", R: "#cc2e20", t: "#ffb08a", T: "#ff7855",
    Y: "#ffbe25", y: "#ffe84b", L: "#c5ea52", l: "#77ba37", g: "#3a8338",
    u: "#2d2833", v: "#474250", w: "#636073", x: "#9499b2", z: "#cbd5dd",
    e: "#79ef9f", E: "#36b875", A: "#f6eddb", B: "#d6c6b6", C: "#a08c83",
    D: "#6e5759",
  };
  const pixels = `
......................................................KKKKKKK
..............................................KKKKKKKKKKKKKKKKKKKKKKKKKKKK
........................................KKKKKKKKKKKKKKKLLLLLKKKKKKKKKKKKKKKKK
......................................KKKKKKKKKKKKKKKKlLLLLLlKKooooooooooKKKKKKK
....................................KKKKKKKKrrrrrKKKlllllllllKKoooooooKKKKKKKKKKKK
...................................KKKKKKKKrttttKKKLLLLLlllllKKKiiiiiKKKKKKKKKKKKKK
.................................KKKKKKKKKKrttttKKlLLLLLllllKKKKKKKKKKKrrrrrRKKKoKKK
...............................KKKKKLLLLLKKrrrrrKKlllllllggKKKKKKKKKKKrttttrrKKKKoKKK
..............................KKKKKlLLLLLKKrrrrrKKlllllllgKKKYyyyyyyKKrttttrrRRKKooKKK
.............................KKKKllllllllKKRrrrKKKKKKKKlllKKYyyyyyyyKKrrrrrrrRRKKKKKKKK
.............................KKKLLLLLllKKKKKKKKKKKKKKKKKllKKYyyyKKKKKKKrrrrrrRKKKKKKKKKK
.............................KKlLLLLLlKKKKKKKKKKrrrrrRKKKgKKYYyKKKKKKKKKrrrrKKKKLLLLLKKKK
.............................KKKKKKKKKKKKiiiiKKrttttrrKKKKKKYKKKKLLLLLKKKRRKKKKlLLLLLlKKK
.............................KKKKKKKKKKKKKKKiKKrttttrrRKyyyyKKKKlLLLLLlKKRKKKlllllllllKKK
............................KKKjiiiiijjjKKKKKKKrrrrrrrKyyyyyyKlllllllllKKKKKLLLLKKKKKKKKK
...........................KKKiiiiiiiiiiiijKKKKKKKKrrrKyyyyyyKLLLLlllllKKKKlLKKKKKKKKKKKKK
..........................KKKiiiiiiiiiiiiiiiiiKKKKKKKKKyyyooyKLLLLlllllKKKKKKKKKKiihoKKgKK
..........................KKjiiiiiiiiiiiiiiiiiiiiiKKKKKKKKKKKKKllllgKKKKKKKKKKiiiiiooKKKKK
..........................KKjiiiiiiiiiiiiiiiiiiiiiiiijKKKKKKKKKKKKKKKKKKKKiiiiiiioooooKKKK
..........................KKjiiiiiijjjjjjjjiiiiiiiiiiiiiiiiiihKKKKKKKiiiiiiiiiiioooopoKKKK
..........................KKjiiihhhhjjooojjjjjjjiiiiiiiiiiiiiiiiiiiiiiiiiiiiiihhoooppoKKKK
..........................KKjiiihhhhjjoojhhjjjjjjjjjiiiiiiiiiiiiiiiiiiiiiihhhhhooooppKKKKK
..........................KKjiiijjjjjjjjjjjjjjjjjjjjjjjjjjjjiiiiiiiiijjjjjhhhhhooopppKKKK
..........................KKjiioooojjjjjiijjjjjjjhhjjjjjjjjjjjjjjoojjjjjhhhhhhooooppoKK
..........................KKjiiooiiiijjjjjjjjjjoohhjjjjjjjjjjjjoooohjjjjhhhhpppoooppKKK
..........................KKjiiooiiiijjjjjjjjjjjjjjiiihhhhjjjjjoooohjjjjjhhppppoopppKK
..........................KKjiiihhjjjjjjhhhhjjjjjjjjjjhhhhjjjjjjjjjjjjjpphhppppoopKoKK
..........................KKjiiihhjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjopphhhhooKKKpKKK........KKKKKK
..........................KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKpKK........KKKKKKKK
..........................KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKoKK.......KKKddddKKK
..........................KKKKKKKuuuuddwwwzuuuKKKKKKKKKuuuuddwwwzuuuuKKKKKKKKKKKKpKKK......KKKddddddKK
..........................KKKKKKKuuudddwwzuuuuKKKKKKKKKuuudddwwzuuuuuKKKKKKKKKKKppKK.......KKdddddcdKK
..........................KKjiKKKuudddwwzuuuuuKKKjjjKKKuudddwwzuuuuuuKKKhhhoKooppoKK.......KKdddddcdKK
..........................KKjiKKKudddwwzuuuuuuKKKjjjKKKudddwwzuuuuuuuKKKhhoooooppKKK.......KKdddddcdKK
..........................KKjiKKKdddwwzuuuuuuuKKKjjjKKKdddwwzuuuuuuuuKKKhhoooopppKK........KKdddddcdKK
..........................KKjjKKKddwwzuuuuuuuwKKKjjjKKKddwwzuuuuuuuuwKKKhhooooppoKK........KKdddddcdKK
..........................KKjjiKKwwwzuuuuuuuwuKKjjjjjKKwwwzuuuuuuuuwuKKhhoooooppKKK.......KKKddddcddKKKKKK
..........................KKjjiKKwwzuuuuuuuwuuKKjjjjjKKwwzuuuuuuuuwuuKKhhoooopppKK........KKdddddcddKKKKKKK
..........................KKhjijKKuuuuuuuuuuuKKjjjjjjjKKuuuuuuuuuuuuKKhhhooooppoKK.......KKKddddcddkkkkkkKKK
..........................KKhjjjiKKKKKKKKKKKKKKjjjjjjjjKKKKKKKKKKKKKKKhhoooooppKKK......KKKdddddddddddddddKKK
..........................KKKjjjiiKKKKKKKKKKKKjjjjjjjjjjKKKKKKKKKKKKKhhhoooopppKK......KKKdddddddddddddddddKKK
...........................KKjjjiiiijjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjjhhhoooopppKK......KKddcccddddkdddddddddKK
...........................KKjjjTtttTTjjjjjjjjjjjjjjjjjjjjjjjTtttTTjjhhoooooppoKK......KKdddddddadkcccccccccKK
...........................KKjjjTTTTTTjjjjKKjjjjjjjjjKKjjjjjjTTTTTTooohhooopppKKK......KKdccddaadddkkkkkkkkdKK
...........................KKjojjjjjjjjjjjKKKKKKKKKKKKKjjjjjjjjjjjoppohhooopppKK......KKKdcccdadddkdddddddddKK
...........................KKhoojoohjjjjjjjKKKKKKKKKKKiijjjjjjjjjjjhhhoooooppoKK.....KKKKdbccaddddkcccccccdKKK
...........................KKhjoojjhjjjjjjjKKKKKKKKKKKiiiiijjjjjjjhhhhoooopppoKK....KKKKKbbbcccddddkkkkkkkkKK
...........................KKhjooojjjjjjjjjjKKRTTTTRKKjjiiijjjjjjjhhhhoooppppKKK...KKKbKKKbbbcccddkddddddddKK
...........................KKKKKKKojhhhjjjjjjKRTTTTRKjjjjjjjjjjjjhhhhoooopppoKK....KKddbKKKbbbcccbkcccccccdKK
...........................KKKKKKKKKKhhooojjjjKKKKKKjjjjjjjjjjjjhhhhoooooKKKoKK....KKdddbKKKbbbcccckkkkkkkKKK
............................KKddbKKKKKKKKpjjjjjjjjjjjjjjjjjjjjoppohoooKKKKKKKKK....KKKdddbKKKbbbcccdddddcbKK
............................KKKddddcKKKKKKKKjjjjjjjjjjjjjjjjjjoooooKKKKKKKcKKK......KKKdddbKKKbbbbbbbbbbbKKK
........................KKKKKKKdddddddcbKKKKKKKjjjjjjhhhjjjjjKKKKKKKKKKcccaaKK.......KKKdddbKKKbbbbbbbbbKKK
.......................KKkkkKKKcccdddddddbbKKKKKKKKKKhhhKKKKKKKKKKKKcccccauaKK........KKKdddbKKKKKKKKKKKKK
......................KKkKKKKKKazcccccddddddbbKKKKKKKKKKKKKKKKaddddccccuuuuaKK........KKKKdddbKKKKKKKKKKK
.....................KKkKKKKKKKadzdccccccdddddddddddKKKKKbbcdddddccccuuuauuaKK.......KkKKKKddKKK
....................KKkKKKKKKKKadzdddzccccccdddddddddddddddddddcccuuuaaauuaKKKK..KKKKkKKKKKKKKK
...................KKkKKKKKKKKKadzzdddwwzcccdddddddddddddddcccccuuudddauuuaKKkKKKKkkkKKKKKKKKK
..................KKkKKKKKK.KKKaazzdddzzwwzzcccccccccccccccccuuuaaaaaauuuuaKKKkkkkKKKKKKKKK
.................KKkKKKKKK...KKazazzadzzzwwwwwzcccccccccccccccaaaaaaauuuuuKKKKKKKKKKKKKKKK
.................KkKKKKKK....KKawzazzazzzzzzzwwwwccccdddddddaaaaaaaauuuuuuKKKKKKKKKKKKKKK
.................KkKKKKK.....KKawwaazaazzzzzbwbbzzKKKdddddbbaaaaauuuuuuuuaKKKKKKKKKKK
.................KkKKKK......KKaxwwaaaaazzzzzbwwwbdddddddbbaaauuuubbucuuuaKK
................KkKKKK.......KKaxxxxwaaaazzzzzzwwwwddddbbbabuuubbbcccuuuwKKK
................KkKKKK.......KKaxxxxddzwaabbbzzzwwwwdbbbbbbubbbccccuuuwwwKK
................KKKKKK.......KKaxxKKddxxxbbbbbbbbwwbbbbbbbbbbbccccuawwwwaKK
................KKKKKK.......KKKwxxxxxxxxxxbbbbbbbbbzbbbbbbbbccbuawwddwwKKK
...............KKKddKKKK......KKwxxxxxdddxxxbbbbzzzzbbbdddddKKKKKwwwwwwwKK
..............KKKddddKKKK.....KKwxxxxxdddxxzzzzzzzzbbbbbbbbbbbawwwwwwwwaKK
.............KKKdddddddKKK....KKwxxxxxxxxxzzzzzzzzwwwwzzzzbbawwxwwwwwwwKKK
............KKKdddddddddKKK...KKKwxxxxxxxxxxxzzzzzzzzzzzwwxxxxxwwwwwKKwKK
............KKdddddddddddKKK...KKKwwxxxxxxxxxxxzzzzzzzxxxxxxxxwwwwwwKKaKK
............KKddddddddddddKK.KKKKKwwwwxxxxKKKxxxxxzzxxxxxxxxwwwwwwKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKK
............KKdddddddwddddKKKKKKKKKwwwwwxxxxxxxxxxxxddddxxxwwwwwwwKKwKKKKKKKKKKKKKKKKKKKKKKKKKKKKKK
............KKcddwddcwbbbdKKKKdddKKKwwwwwwxxxxxxxxxwwwwwwwwwwwwwwwwaKKKDDDDDDDBBBdddddddddddddKKKKKK
............KKcccwcccwbbbKKKddDDDDKKKKawwwwwwwwwwwwwwwwwwwwwwwwwwwaKKKDDDDDDDBBddddddddddddBKKKKKKKK
............KKcccwcccwcccKKDkkkkkkkKKKKKKKKKwwwwwwwwwwwwwwwwwwwwKKKKKkkkkDDDDddddddddddddKKKKKKKaaKK
............KKKKKKKKKKKKKKKDkkkkkkkkkKKKKKKKKKKKKwwwwwwwwwaaKKKKKKKKkkkkkDDDddddddddddBKKKKKKaauawKK
.............KKKKKKKKKKKKKDDDDDDDDDDDKKKKKKKKKKKKKKKKKKKKKKKKKKKKDDDDDDDDDDdddddddddBKKKKKKaaaauwwKK
..............KKKddddddddDDDDDDDDDDDKKkKKKKKDDDDKKKKKKKKKKKKKDDDDDDDDDDDdddddddddBKKKKKKKaaauwwuwwKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKkKKKKKKKKKKKKKKKKKKKKKKKKKKKaaauwwuwwuwwKK
............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKaaaawuwwuwwwwwKK
............KKcdAAAAAAAAAAAAAAAAKKdddddccccKKAAAAAAAKKKKKKKKKKKKKKKKKKKKKKKKAAAAACKKawuwwuwwuwwwwvKK
............KKcdAAAAwwwAAAAAAKKKKKdddddccccKKKdAkdAAKwKKdddddccccKKwwwwvvvvKAAAAACKKwwuwwuwwwwwvvvKK
............KKcdADAAueEAAeEAKKKKKKKrrrrrrRRRKKdAkdAKKKKKdddddccccKKKuuvveevKAADAACKKwwuwwwwwwvvvvKKK
............KKcdADAAuEEAAEEKKKddddKrddrrrRRRKKdAkdKKKKKKKrrrrrrRRRKKuuvveevKAADAACKKwwuwwwwvvvvKKKK
............KKcdAAAAwwwAAAKKKKddddrrrrrrrRRRKKdAkKKKddddKrddrrrRRRKKvvvvvvvKAAAAACKKwwwwwvvvKKKKKKK
............KKcdAAAAdddAAAKKddddddrddrrrrRRRKKKAKKKKddddrrrrrrrRRRKKKKKKKKKKAAAAACKKwwwvvvKKKKKKKaKK
............KKcdAAAAAAAAAKKKddddddrRRRRRRRRRbKKAKKddddddrddrrrrRRRKKKCCCCCCCAAAAACKKwvvvKKKKKKKaaaKK
............KKcBBBBBBBBBBKKkkkkkkkkkkkkkkkkkkKKKKKddddddrRRRRRRRRRbKKdddddddBBBBBCKKvKKKKKKKaaaaaaKK
............KKCCCCCCCCCCCKKcddddddddddddddbbbKKKKkkkkkkkkkkkkkkkkkkKKCCCCCCCCCCCCCKKKKKKKKaaaaauawKK
.............KKKKKKKKKKKKKKKKddaaaaaaaaaaaadKKKKKcddddddddddddddbbbKKKKKKKKKKKKKKKKKKKKKaaaaaaauwwKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKddaaaaaaaaaaaadKKKKKKKKKKKKKKKKKKKaaaaaaauwwuwwKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKaaaaaauwwuwwuwwKK
............KKKdddddddddddddddddddddddddddddddddddKKKKKKKKKKKKKKKKKdddddddddddddddKKaaaawuwwuwwwwwKK
............KKcdAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAKKKKKKKKKKKKKKKKKKKKKKKKAAAAACKKawuwwuwwuwwwwvKK
............KKcdAAAAwwwAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKwwwwwwwwwwwwwwwwwwvvvvKAAAAACKKwwuwwuwwwwwvvvKK
............KKcdADAAueEAAeEAAAkdAkdAkdAkdAkdAkdAkdAAKvuuuuuuuuuuuuuuuuvvYYvKAADAACKKwwuwwwwwwvvvvKKK
............KKcdADAAuEEAAEEAAAkdAkdAkdAkdAkdAkdAkdAAKvuuuuuuuuuuuuuuuuvvYYvKAADAACKKwwuwwwwvvvvKKKK
............KKcdAAAAwwwAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKvvvvvvvvvvvvvvvvvvvvvvKAAAAACKKwwwwwvvvKKKKKKK
............KKcdAAAAdddAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKKKKKKKKKKKKKKKKKKKKKKKKAAAAACKKwwwvvvKKKKKKKaKK
............KKcdAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACCCCCCCCCCCCCCCCCCCCCCCCAAAAACKKwvvvKKKKKKKaaaKK
............KKcBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBddddddddddddddddddddddddBBBBBCKKvKKKKKKKaaaaaaKK
............KKCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCKKKKKKKKaaaaauawKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKaaaaaaauwwKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKaaaaaaauwwuwwKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKaaaaaauwwuwwuwwKK
............KKKdddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddKKaaaawuwwuwwwwwKK
............KKcdAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAKKKKKKKKKKKKKKKKKKKKKKKKAAAAACKKawuwwuwwuwwwwvKK
............KKcdAAAAwwwAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKwwwwwwwwwwwwwwwwwwvvvvKAAAAACKKwwuwwuwwwwwvvvKK
............KKcdADAAueEAAyoAAAkdAkdAkdAkdAkdAkdAkdAAKvuuuuuuuuuuuuuuuuvveevKAADAACKKwwuwwwwwwvvvvKKK
............KKcdADAAuEEAAooAAAkdAkdAkdAkdAkdAkdAkdAAKvuuuuuuuuuuuuuuuuvveevKAADAACKKwwuwwwwvvvvKKKK
............KKcdAAAAwwwAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKvvvvvvvvvvvvvvvvvvvvvvKAAAAACKKwwwwwvvvKKKKK
............KKcdAAAAdddAAAAAAAkdAkdAkdAkdAkdAkdAkdAAKKKKKKKKKKKKKKKKKKKKKKKKAAAAACKKwwwvvvKKKKKKK
............KKcdAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACCCCCCCCCCCCCCCCCCCCCCCCAAAAACKKwvvvKKKKKKKKK
............KKcBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBddddddddddddddddddddddddBBBBBCKKvKKKKK
............KKCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCKKKKKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKK
.............KKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKKK
.................KKvvvvvvKK.........................................KKvvvvvvKK
.................KKKKKKKKKK.........................................KKKKKKKKKK
.................KKKKKKKKKK.........................................KKKKKKKKKK`;
  const ctx = mascot.getContext("2d");
  pixels.split("\n").forEach((row, y) => {
    for (let x = 0; x < row.length; x++) {
      if (row[x] === ".") continue;
      ctx.fillStyle = colors[row[x]];
      ctx.fillRect(x, y, 1, 1);
    }
  });
}

const landscape = document.querySelector("#landscape");
const context = landscape.getContext("2d");

function box(color, x, y, width = 1, height = 1) {
  context.fillStyle = color;
  context.fillRect(x, y, width, height);
}

function disc(color, x, y, radius) {
  for (let dy = -radius; dy <= radius; dy++) {
    const dx = Math.floor(Math.sqrt((radius + .4) ** 2 - dy * dy));
    box(color, x - dx, y + dy, dx * 2 + 1);
  }
}

function paint() {
  const width = landscape.clientWidth;
  const height = landscape.clientHeight;
  const mobile = window.matchMedia("(max-width: 800px)").matches;
  const heroWidth = document.querySelector(".hero").clientWidth;
  const scale = mobile ? Math.min(width * .91, 480) / 158 : Math.min(height / 174, width / 300, 4.4);
  const w = Math.round(width / scale);
  const h = Math.round(height / scale);
  landscape.width = w;
  landscape.height = h;
  const night = document.documentElement.classList.contains("night");
  const center = Math.round(w / 2 + (mobile ? 0 : heroWidth * .26 / scale));
  const base = h - 18;
  const color = (day, dark) => night ? dark : day;
  const sky = color("#fff7e7", "#171729");
  const gradient = context.createLinearGradient(0, base - 127, 0, base);
  gradient.addColorStop(0, sky);
  gradient.addColorStop(.56, color("#ffedcc", "#403660"));
  gradient.addColorStop(1, color("#ffd190", "#ad647a"));
  box(gradient, 0, 0, w, h);

  if (night) {
    disc("#fff5bc", center + 54, base - 106, 16);
    disc(gradient, center + 48, base - 111, 14);
  } else {
    const sunX = center + 40;
    const sunY = base - 91;
    disc("#ffca59", sunX, sunY, 28);
    for (const row of [6, 11, 15, 18, 21, 24, 26]) {
      box(gradient, sunX - 28, sunY + row, 57, row > 15 ? 2 : 1);
    }
  }

  let seed = 46;
  function random(limit) {
    seed = seed * 16807 % 2147483647;
    return Math.floor((seed / 2147483647) * limit);
  }

  function cloud(x, y, size) {
    const white = color("#fffdf3", "#554c77");
    const shadow = color("#ffe4b6", "#463c6a");
    box(shadow, x, y, size, 2);
    box(shadow, x + 4, y + 2, Math.floor(size * .6));
    box(white, x + 2, y - 1, size - 2, 2);
    box(white, x - 4, y, 4);
    for (let i = 0; i < size - 9; i += 6) {
      const tall = 2 + Math.round(5 * Math.sin(i / size * Math.PI)) + random(3);
      box(white, x + i + 4, y - tall + 2, 10, tall - 1);
      box(white, x + i + 6, y - tall, 6, tall);
    }
    box(white, x + size + 3, y, 5);
    box(shadow, x + size - 8, y + 4, 7);
  }
  for (let i = 0; i < w / 3; i++) {
    const x = random(w);
    const y = base - 136 + random(109);
    if (night && (x > center - 76 || x < 12)) box(i % 2 ? "#9d99c6" : "#f6d7ab", x, y);
  }
  cloud(center - 68, base - 78, 24);
  cloud(center + 55, base - 78, 43);
  cloud(center - 47, base - 110, 24);
  const margin = Math.round((width - heroWidth) / (2 * scale));
  if (!mobile) cloud(Math.min(margin - 45, -9), base - 55, 33);

  function mesa(x, y, width, height, light, shade) {
    const ledge = Math.round(height / 3);
    const wall = height - ledge;
    const section = Math.ceil(width * .4);
    for (let i = 0; i < height; i++) {
      const skirt = Math.max(0, i - wall);
      const edge = Math.floor(i / 10) + Math.ceil(skirt ** 1.38 * .55);
      const inset = i < 2 ? 1 : 0;
      const start = x - edge + inset;
      const end = x + width + edge - inset;
      box(light, start, y + i, end - start);
      const cut = x + section - Math.floor(i / 7) - Math.floor(skirt * .65);
      box(shade, cut, y + i, end - cut);
      if (i > 1 && i < wall) {
        box(light, cut + 2, y + i, 1);
        if (width > 13 && i > 4) box(light, cut + 5, y + i, 2);
        if (width > 8 && i < ledge) box(shade, cut - 3, y + i, 1);
      }
    }
    box(shade, x - 2, y + height, width + 5, Math.max(1, base - y - height));
    box(light, x - 1, y + 2, width + 2, 2);
  }

  const far = color("#ffdda2", "#69496e");
  const haze = color("#ffd090", "#5a4366");
  const sand = color("#ffc16e", "#975774");
  const clay = color("#f5a463", "#794965");
  const rust = color("#de7543", "#563d5f");
  const earth = color("#b85434", "#3d304f");
  const horizon = base - 9;
  function ridge(y, relief, tone, offset) {
    for (let x = 0; x < w; x++) {
      const t = x + offset;
      const wave = Math.sin(t / 12) + .5 * Math.sin(t / 7) + .3 * Math.cos(t / 3);
      const slope = Math.max((x - center + 110) / 40, (margin - x) / 28);
      const range = mobile ? relief : relief * Math.max(.35, Math.min(1, slope));
      const top = y - Math.round(range * (.8 + .55 * wave)) + random(2);
      box(tone, x, top, 1, h - top);
    }
  }
  ridge(horizon + 1, 12, far, 1);
  mesa(center - 72, base - 48, 11, 32, far, haze);
  mesa(center - 58, base - 53, 8, 38, far, haze);
  mesa(center + 49, base - 60, 18, 36, far, haze);
  if (!mobile) mesa(-6, base - 41, 13, 30, far, haze);
  if (margin > 58) {
    mesa(23, base - 48, 14, 32, far, haze);
    mesa(w - 18, base - 43, 20, 33, far, haze);
  }
  ridge(horizon + 4, 11, haze, 35);
  mesa(center + 73, base - 54, 20, 36, sand, clay);
  mesa(center + 68, base - 43, 4, 26, sand, clay);
  mesa(center + 46, base - 34, 8, 19, sand, clay);
  ridge(horizon + 4, 7, sand, 15);
  ridge(horizon + 7, 8, clay, 44);
  for (let i = 0; i < w / 3; i++) {
    box(random(2) ? sand : haze, random(w), horizon + random(7), random(13));
  }
  ridge(base + 5, 6, rust, 12);
  ridge(base + 6, 4, clay, 61);
  box(sand, 0, base + 1, w, 18);
  box(haze, 0, base + 2, w, 2);
  for (let i = 0; i < w; i++) {
    box([clay, haze, far][random(3)], random(w), base + 1 + random(16), 1 + random(8));
  }

  function sparkle(x, y, size) {
    const tint = color("#ff912f", "#ffea94");
    for (let i = 0; i < size; i++) {
      const reach = Math.floor(size / (i + 1)) - 1;
      box(tint, x - reach, y - i, reach * 2 + 1);
      box(tint, x - reach, y + i, reach * 2 + 1);
    }
    if (size > 3) box(color("#ffe880", "#fff"), x, y);
  }
  sparkle(center - 43, base - 104, 5);
  sparkle(center - 50, base - 95, 3);
  sparkle(center + 64, base - 68, 4);

  function cactus(x, y, height, skew) {
    const green = color("#567e47", "#355262");
    const dark = color("#36563d", "#28344c");
    const celadon = color("#92b44e", "#548c91");
    const lime = color("#bfcd58", "#89afa0");
    const radius = Math.floor(height / 10);
    const high = y - height;
    function stalk(cx, top, bottom, r) {
      box(dark, cx - r, top + 2, r * 2 + 1, bottom - top - 2);
      box(dark, cx - r + 1, top + 1, r * 2 - 1, 2);
      box(dark, cx - r + 2, top, r * 2 - 3, 1);
      box(green, cx - r + 1, top + 2, r * 2 - 2, bottom - top - 3);
      box(celadon, cx - r + 1, top + 3, r - 1, bottom - top - 4);
      box(lime, cx - r + 1, top + 3, 1, Math.max(2, bottom - top - 6));
      box(lime, cx - r + 2, top + 2, r - 1);
      for (let j = top + 6; j < bottom - 2; j += 5) {
        box(dark, cx + 1, j, 1, 2);
        box(green, cx - r, j + 2);
      }
    }
    for (const dir of [-1, 1]) {
      const cx = x + dir * (radius * 3 + 1);
      const a = high + 2 * radius + (dir === skew ? radius * 2 : 0);
      const b = a + radius * 4;
      stalk(cx, a, b - 2, radius - 1);
      box(dark, Math.min(x, cx) - radius + 2, b - radius * 2, radius * 5 - 2, radius * 2 - 1);
      box(dark, Math.min(x, cx), b - 1, radius * 3 + 2);
      box(green, Math.min(x, cx) - radius + 3, b - radius * 2 + 1, radius * 5 - 4, radius * 2 - 2);
      box(celadon, Math.min(x, cx), b - radius * 2 + 1, radius * 3 + 1);
    }
    stalk(x, high, y, radius);
    box(dark, x - radius, y - 1, radius * 2 + 2);
    box(color("#ab442d", "#aa4772"), x, high - 2, 3, 3);
    box(color("#ff6340", "#f47d91"), x - 1, high - 3, 2, 3);
    box(color("#ff8250", "#ffbb9b"), x + 2, high - 3, 2, 2);
    box(earth, x - radius * 2, y, radius * 6);
  }

  function rock(x, y, r) {
    box(earth, x - 2, y, r * 2 + 5);
    box(rust, x, y - 2, r * 2, 2);
    box(earth, x + r, y - 2, r + 1, 2);
    box(rust, x + 2, y - r, r * 2 - 3, r - 1);
    box(clay, x + 2, y - r, r + 1, 2);
    box(sand, x + 3, y - r, r - 1);
    box(clay, x, y - 2, 3);
  }

  function grass(x, y) {
    const leaf = color("#8c8637", "#4c5d79");
    const tip = color("#c4af40", "#7384a2");
    for (const side of [1, -1]) {
      for (let j = 0; j < 3; j++) {
        const length = random(5) + 3;
        for (let i = 0; i < length; i++) {
          const offset = side * Math.floor(i * j * .8);
          box(i === length - 1 ? tip : leaf, x + offset, y - i, 2, 2);
        }
      }
    }
    box(earth, x - 4, y + 1, 11);
  }
  const left = center - 68;
  const right = Math.min(center + 78, w - 15);
  cactus(right, base + 3, mobile ? 32 : 41, -1);
  cactus(left, base, 32, 1);
  if (!mobile) cactus(Math.min(margin - 17, 17), base + 4, 32, -1);
  for (let x = 0; x < w; x += 12 + random(24)) {
    if (Math.abs(x - center) > 57) grass(x, base + random(7));
  }
  for (let i = 0; i < w / 9; i++) {
    const x = random(w);
    if (Math.abs(x - center) > 50) rock(x, base + random(11), 2 + random(4));
  }
  grass(right - 9, base + 2);
  grass(right + 6, base + 4);
  rock(left - 10, base + 4, 6);
  rock(left + 7, base + 4, 3);
  grass(left + 1, base + 2);
  rock(right - 4, base + 5, 6);
  for (let x = 0; x < w; x += 2) {
    const y = base + 14 + Math.floor(Math.sin(x / 9) * 1.8) + random(3);
    box(clay, x, y - 1, 2, 6);
    box(rust, x, y + random(3), 2, 5);
  }

  for (let y = 0; y < 7; y++) {
    const r = 57 - Math.abs(y - 3) ** 2;
    box(rust, center - r - random(4), base - 1 + y, 2 * r + random(8));
    if (y < 5) box(earth, center - r + 7, base - 1 + y, 2 * r - 13);
  }
  cheer.style.left = (center - 56) / w * 100 + "%";
  cheer.style.top = (base - 123) / h * 100 + "%";
  cheer.style.width = mascot.width / w * 100 + "%";
  cheer.hidden = false;
}

let resetSmile;
cheer.addEventListener("click", () => {
  clearTimeout(resetSmile);
  cheer.classList.add("happy");
  resetSmile = setTimeout(() => cheer.classList.remove("happy"), 1500);
});

new ResizeObserver(paint).observe(landscape);
new MutationObserver(paint).observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
