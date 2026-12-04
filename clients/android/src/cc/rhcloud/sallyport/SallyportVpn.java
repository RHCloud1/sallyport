package cc.rhcloud.sallyport;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.content.SharedPreferences;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.net.LocalSocketAddress;
import android.net.Network;
import android.net.VpnService;
import android.os.Build;
import android.os.ParcelFileDescriptor;
import android.util.Log;

import java.io.BufferedReader;
import java.io.FileDescriptor;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.InetAddress;
import java.nio.charset.StandardCharsets;
import java.security.SecureRandom;
import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;

/**
 * The VPN: it sets up the interface, starts the Go core (libsallyport.so,
 * run as a program) and hands it the interface over a local socket. The core
 * does the networking; this class only manages its life and the notification.
 * The app's own traffic, and so the core's, stays outside the VPN.
 */
public class SallyportVpn extends VpnService {
    static final String ACTION_START = "start";
    static final String ACTION_STOP = "stop";
    static final String ACTION_RESTART = "restart";
    static final String ACTION_MODE = "mode";

    static final int IDLE = 0, CONNECTING = 1, CONNECTED = 2;

    interface Listener {
        void onStateChanged();
    }

    static volatile int state = IDLE;
    /** Why the last connection ended, shown under the button. */
    static volatile String message = "";
    static final List<Listener> listeners = new CopyOnWriteArrayList<>();

    private static final String TAG = "Sallyport";
    private static final int NOTIFY_ID = 1;

    private ParcelFileDescriptor tun;
    private Process core;
    private OutputStream coreIn;
    private Thread worker;
    /** Bumped by every start and stop; a worker from an older one exits quietly. */
    private int gen;

    private static void setState(int s, String msg) {
        state = s;
        message = msg == null ? "" : msg;
        for (Listener l : listeners) l.onStateChanged();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        // A null intent is the system restarting us, or always-on VPN.
        String action = intent == null || intent.getAction() == null ? ACTION_START : intent.getAction();
        switch (action) {
            case ACTION_STOP:
                stop("");
                break;
            case ACTION_MODE:
                sendMode();
                showNotification();
                break;
            case ACTION_RESTART:
                shutdown();
                begin();
                break;
            default:
                if (worker == null) begin();
        }
        return START_NOT_STICKY;
    }

    private void begin() {
        showNotification();
        setState(CONNECTING, "");
        final int my;
        synchronized (this) {
            my = ++gen;
        }
        worker = new Thread(() -> run(my), "sallyport");
        worker.start();
    }

    private synchronized boolean current(int my) {
        return my == gen;
    }

    /** Stops the service, unless a newer start or a stop came since run(my) began. */
    private void fail(int my, String msg) {
        if (current(my)) stop(msg);
    }

    private void run(int my) {
        SharedPreferences prefs = Prefs.get(this);
        String link = Prefs.link(prefs);
        if (link.isEmpty()) {
            fail(my, getString(R.string.need_link));
            return;
        }
        String dns = systemDns();
        try {
            Builder b = new Builder()
                    .setSession(getString(R.string.app_name))
                    .setMtu(1500)
                    .addAddress("172.19.0.1", 30)
                    .addRoute("0.0.0.0", 0)
                    .addAddress("fdfe:dcba:9876::1", 126)
                    .addRoute("::", 0)
                    .addDnsServer("172.19.0.2");
            b.addDisallowedApplication(getPackageName());
            if (Build.VERSION.SDK_INT >= 29) b.setMetered(false);
            ParcelFileDescriptor fd = b.establish();
            if (fd == null) {
                fail(my, getString(R.string.vpn_denied));
                return;
            }
            synchronized (this) {
                if (my != gen) {
                    closeQuietly(fd);
                    return;
                }
                tun = fd;
            }

            byte[] rnd = new byte[8];
            new SecureRandom().nextBytes(rnd);
            StringBuilder name = new StringBuilder("sallyport-");
            for (byte x : rnd) name.append(String.format("%02x", x));
            final String sock = name.toString();
            LocalServerSocket server = new LocalServerSocket(sock);

            String exe = getApplicationInfo().nativeLibraryDir + "/libsallyport.so";
            Process p = new ProcessBuilder(exe, "tun", "-fdsock", sock, "-link", link,
                    "-mode", Prefs.mode(prefs), "-dns", dns,
                    "-brutal", String.valueOf(Prefs.brutal(prefs))).start();
            synchronized (this) {
                if (my != gen) {
                    p.destroy();
                    closeQuietly(server);
                    return;
                }
                core = p;
                coreIn = p.getOutputStream();
            }
            logStream(p);
            // If the core dies before taking the interface, accept() would
            // wait forever: connect to ourselves to release it.
            final boolean[] accepted = {false};
            Thread guard = new Thread(() -> {
                try {
                    p.waitFor();
                } catch (InterruptedException ignored) {
                }
                synchronized (accepted) {
                    if (accepted[0]) return;
                }
                try (LocalSocket dummy = new LocalSocket()) {
                    dummy.connect(new LocalSocketAddress(sock));
                } catch (IOException ignored) {
                }
            });
            guard.setDaemon(true);
            guard.start();
            try (LocalSocket s = server.accept()) {
                synchronized (accepted) {
                    accepted[0] = true;
                }
                s.setFileDescriptorsForSend(new FileDescriptor[] {fd.getFileDescriptor()});
                s.getOutputStream().write(1);
                s.getOutputStream().flush();
                s.getInputStream().read(); // returns when the core has it and hangs up
            } catch (IOException e) {
                Log.w(TAG, "handing over the interface", e);
            } finally {
                closeQuietly(server);
            }

            String last = "";
            BufferedReader out = new BufferedReader(new InputStreamReader(p.getInputStream(), StandardCharsets.UTF_8));
            for (String line; (line = out.readLine()) != null; ) {
                if (line.equals("ready") && current(my)) {
                    setState(CONNECTED, "");
                    showNotification();
                } else if (line.startsWith("error: ")) {
                    last = line.substring(7);
                }
            }
            int code = p.waitFor();
            fail(my, last.isEmpty() ? "内核已退出 (" + code + ")" : last);
        } catch (Exception e) {
            Log.e(TAG, "vpn", e);
            fail(my, e.getMessage());
        }
    }

    /** Copies the core's log to logcat. */
    private void logStream(Process p) {
        Thread t = new Thread(() -> {
            try (BufferedReader r = new BufferedReader(new InputStreamReader(p.getErrorStream(), StandardCharsets.UTF_8))) {
                for (String line; (line = r.readLine()) != null; ) Log.i(TAG, line);
            } catch (IOException ignored) {
            }
        });
        t.setDaemon(true);
        t.start();
    }

    /** The phone network's DNS servers, for direct names and finding the server. */
    private String systemDns() {
        StringBuilder sb = new StringBuilder();
        try {
            ConnectivityManager cm = getSystemService(ConnectivityManager.class);
            Network n = cm.getActiveNetwork();
            LinkProperties lp = n == null ? null : cm.getLinkProperties(n);
            if (lp != null) {
                for (InetAddress a : lp.getDnsServers()) {
                    if (sb.length() > 0) sb.append(',');
                    sb.append(a.getHostAddress());
                }
            }
        } catch (Exception e) {
            Log.w(TAG, "dns", e);
        }
        return sb.toString();
    }

    private void sendMode() {
        String line = "mode " + Prefs.mode(Prefs.get(this)) + "\n";
        synchronized (this) {
            if (coreIn == null) return;
            try {
                coreIn.write(line.getBytes(StandardCharsets.UTF_8));
                coreIn.flush();
            } catch (IOException e) {
                Log.w(TAG, "mode", e);
            }
        }
    }

    /** Ends the core and the interface but keeps the service. */
    private synchronized void shutdown() {
        gen++;
        if (core != null) core.destroy();
        core = null;
        closeQuietly(coreIn);
        coreIn = null;
        closeQuietly(tun);
        tun = null;
        worker = null;
    }

    private void stop(String msg) {
        shutdown();
        if (Build.VERSION.SDK_INT >= 24) stopForeground(STOP_FOREGROUND_REMOVE);
        else stopForeground(true);
        stopSelf();
        setState(IDLE, msg);
    }

    @Override
    public void onRevoke() {
        stop("VPN 已被系统或其他应用关闭");
    }

    @Override
    public void onDestroy() {
        if (state != IDLE) stop(message);
        super.onDestroy();
    }

    private void showNotification() {
        NotificationManager nm = getSystemService(NotificationManager.class);
        Notification.Builder nb;
        if (Build.VERSION.SDK_INT >= 26) {
            nm.createNotificationChannel(new NotificationChannel("vpn", getString(R.string.notif_channel),
                    NotificationManager.IMPORTANCE_LOW));
            nb = new Notification.Builder(this, "vpn");
        } else {
            nb = new Notification.Builder(this);
        }
        int pf = PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT;
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, MainActivity.class), pf);
        PendingIntent stop = PendingIntent.getService(this, 1,
                new Intent(this, SallyportVpn.class).setAction(ACTION_STOP), pf);
        SharedPreferences prefs = Prefs.get(this);
        String mode = getString(Prefs.mode(prefs).equals(Prefs.MODE_GLOBAL) ? R.string.mode_global : R.string.mode_rule);
        String title = getString(state == CONNECTED ? R.string.state_on : R.string.state_connecting) + " · " + mode;
        Notification n = nb.setSmallIcon(R.drawable.ic_notify)
                .setContentTitle(title)
                .setContentText(Prefs.linkName(Prefs.link(prefs)))
                .setContentIntent(open)
                .setOngoing(true)
                .addAction(new Notification.Action.Builder(null, getString(R.string.notif_stop), stop).build())
                .build();
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIFY_ID, n, 1024 /* ServiceInfo.FOREGROUND_SERVICE_TYPE_SYSTEM_EXEMPTED */);
        } else {
            startForeground(NOTIFY_ID, n);
        }
    }

    private static void closeQuietly(java.io.Closeable c) {
        if (c == null) return;
        try {
            c.close();
        } catch (IOException ignored) {
        }
    }

    private static void closeQuietly(LocalServerSocket s) {
        try {
            s.close();
        } catch (IOException ignored) {
        }
    }
}
