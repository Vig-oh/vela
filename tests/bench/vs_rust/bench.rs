// Head-to-head benchmark suite matching tests/bench/vs_rust/bench.vela.
// Run both via: bash tests/bench/vs_rust/run_vs_rust.sh
use std::collections::HashMap;
use std::hint::black_box;
use std::time::Instant;

fn fib(n: i64) -> i64 {
    if n <= 1 { n } else { fib(n - 1) + fib(n - 2) }
}

fn count_primes(limit: i64) -> i64 {
    let mut count = 0i64;
    let mut n = 2i64;
    while n < limit {
        let mut is_prime = true;
        let mut d = 2i64;
        while d * d <= n {
            if n % d == 0 {
                is_prime = false;
                break;
            }
            d += 1;
        }
        if is_prime {
            count += 1;
        }
        n += 1;
    }
    count
}

fn main() {
    let t0 = Instant::now();
    let f = fib(black_box(38));
    let d1 = t0.elapsed().as_millis();

    let t1 = Instant::now();
    let p = count_primes(black_box(200_000));
    let d2 = t1.elapsed().as_millis();

    let t2 = Instant::now();
    let mut s = String::new();
    for _ in 0..200_000 {
        s.push('a');
    }
    let d3 = t2.elapsed().as_millis();

    let t3 = Instant::now();
    let mut m: HashMap<i64, i64> = HashMap::new();
    for i in 0..50_000i64 {
        m.insert(i, i * 3);
    }
    let mut sum = 0i64;
    for i in 0..50_000i64 {
        sum += m.get(&i).copied().unwrap_or(0);
    }
    let d4 = t3.elapsed().as_millis();

    let t4 = Instant::now();
    let mut xs: Vec<i64> = Vec::new();
    for i in 0..500_000i64 {
        xs.push(i);
    }
    let d5 = t4.elapsed().as_millis();

    println!("fib={f} ({d1}ms)");
    println!("primes={p} ({d2}ms)");
    println!("str={} ({d3}ms)", black_box(s.len()));
    println!("map={sum} ({d4}ms)");
    println!("list={} ({d5}ms)", black_box(xs.len()));
}
